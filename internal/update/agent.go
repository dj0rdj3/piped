package update

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"piped/internal/capacity"
	"piped/internal/recovery"
)

const updateMaintenanceTimeout = 30 * time.Minute

type Metadata struct {
	Version string `json:"version"`
	Schema  string `json:"schema"`
}

func (m Metadata) validate() error {
	if _, err := parseVersion(m.Version); err != nil {
		return err
	}
	digest, err := hex.DecodeString(m.Schema)
	if err != nil || len(digest) != 32 {
		return errors.New("invalid release schema fingerprint")
	}
	return nil
}

type Status struct {
	Current   string  `json:"current"`
	Available Release `json:"available"`
	Managed   bool    `json:"managed"`
	Phase     string  `json:"phase"`
	Message   string  `json:"message"`
}

// deployment owns only the operator-selected executable or container.
// Prepare must finish verification before Stop can affect the running server.
type deployment interface {
	Current(context.Context) (Metadata, error)
	Prepare(context.Context, Release, Metadata) error
	Abort(context.Context) error
	Stop(context.Context) error
	Backup(context.Context) error
	Replace(context.Context) error
	Start(context.Context) error
	Healthy(context.Context, string) error
	Rollback(context.Context) error
	Close() error
}

type Agent struct {
	synchronize  func(context.Context) error
	ready        func(context.Context) error
	waiting      bool
	waitingNonce string
	mu           sync.Mutex
	status       Status
	checker      *Checker
	deployment   deployment
	directory    string
	download     *http.Client
	authority    func(context.Context) (releaseAuthority, error)
	busy         bool
	closing      bool
	generation   uint64
	wg           sync.WaitGroup
}

func newAgent(target deployment, directory string) *Agent {
	return &Agent{deployment: target, directory: directory, download: downloadClient(), authority: officialReleaseAuthority, checker: NewChecker(), status: Status{Managed: true, Phase: "idle"}}
}

func (a *Agent) snapshot() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

func (a *Agent) progress(phase, message string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status.Phase, a.status.Message = phase, message
}

func (a *Agent) check(ctx context.Context) error {
	a.mu.Lock()
	busy := a.busy || a.waiting || a.closing
	generation := a.generation
	a.mu.Unlock()
	if busy {
		return nil
	}
	metadata, err := a.deployment.Current(ctx)
	var permission *updatePermissionError
	blocked := errors.As(err, &permission)
	var release Release
	if err == nil || blocked {
		var checkErr error
		release, checkErr = a.checker.Latest(ctx, metadata.Version)
		if !blocked {
			err = checkErr
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy || a.closing || a.generation != generation {
		return nil
	}
	if err != nil && !blocked {
		return err
	}
	if blocked {
		a.status.Phase = "idle"
		a.status.Message = permission.Error()
	} else if !a.status.Managed {
		a.status.Message = ""
	}
	a.status.Managed = !blocked
	a.status.Current, a.status.Available = metadata.Version, release
	if a.status.Phase == "complete" && release.Version != "" {
		a.status.Phase, a.status.Message = "idle", ""
	}
	return nil
}

func (a *Agent) start(ctx context.Context, version string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closing || ctx.Err() != nil || a.busy || a.waiting || !a.status.Managed || version == "" || version != a.status.Available.Version {
		return false
	}
	a.busy = true
	a.generation++
	a.status.Phase, a.status.Message = "downloading", "Downloading and verifying Piped and official plugins."
	release := a.status.Available
	a.wg.Go(func() {
		defer func() {
			a.mu.Lock()
			a.busy = false
			a.mu.Unlock()
		}()
		bounded, cancel := context.WithTimeout(ctx, updateMaintenanceTimeout)
		defer cancel()
		a.apply(bounded, release)
	})
	return true
}

func (a *Agent) apply(ctx context.Context, release Release) {
	current, err := a.deployment.Current(ctx)
	if err == nil {
		installed, installedErr := parseVersion(current.Version)
		candidate, candidateErr := parseVersion(release.Version)
		if installedErr != nil || candidateErr != nil || !newer(candidate, installed) {
			err = errors.New("selected release is no longer newer than the installed version")
		} else {
			var verified context.Context
			err = capacity.Check(ctx)
			if err == nil {
				verified, err = a.authenticateRelease(ctx, current, release)
			}
			if err == nil {
				ctx = verified
				err = prepareOfficialPlugins(ctx, a.download, a.directory, current.Version, release.Version)
			}
			if err == nil {
				err = a.deployment.Prepare(ctx, release, current)
			}
		}
	}
	if err != nil {
		slog.Error("update verification failed", "error", err)
		cleanOfficialCandidate(a.directory, current.Version, release.Version)
		a.progress("failed", "Update verification failed. The running installation was not changed. Check the updater logs.")
		return
	}
	if err := capacity.Check(ctx); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if err := a.deployment.Abort(cleanup); err != nil {
			slog.Error("prepared update cleanup failed", "error", err)
			a.mu.Lock()
			a.closing = true
			a.status.Available = Release{}
			a.status.Phase, a.status.Message = "failed", "Update stopped before restart. Prepared state could not be cleaned up; retain recovery files and restart the updater after resolving the storage error."
			a.mu.Unlock()
			return
		}
		cleanOfficialCandidate(a.directory, current.Version, release.Version)
		a.progress("failed", "Update stopped before restart because local storage capacity is low or unavailable.")
		return
	}
	a.progress("restarting", "Restarting Piped. Running jobs will be interrupted.")
	err = a.deployment.Stop(ctx)
	if err == nil {
		a.progress("backing_up", "Creating and verifying an encrypted installation checkpoint.")
		err = a.deployment.Backup(ctx)
		if err == nil {
			a.progress("restarting", "Preparing the updated database and starting Piped.")
		}
	}
	if err == nil {
		err = a.deployment.Replace(ctx)
	}
	if err == nil {
		err = a.deployment.Start(ctx)
	}
	if err == nil {
		a.progress("checking", "Waiting for the updated server to become ready.")
		err = a.deployment.Healthy(ctx, release.Version)
	}
	if errors.Is(err, errHandoff) {
		a.mu.Lock()
		a.closing, a.waiting = true, true
		if transfer, ok := a.deployment.(interface{ handoffNonce() string }); ok {
			a.waitingNonce = transfer.handoffNonce()
		}
		a.status.Phase, a.status.Message = "checking", "Updating the updater companion."
		a.mu.Unlock()
		return
	}
	if errors.Is(err, errNativeRefresh) {
		a.mu.Lock()
		a.closing = true
		a.status.Phase, a.status.Message = "checking", "Refreshing the native updater supervisor."
		a.mu.Unlock()
		return
	}
	if err != nil {
		slog.Error("updated server failed", "error", err)
		a.progress("rolling_back", "The updated server did not become ready. Restoring the previous version.")
		// Recovery has its own budget, including when the update was cancelled.
		recoveryContext, cancel := context.WithTimeout(context.Background(), updateMaintenanceTimeout)
		defer cancel()
		if err := a.deployment.Rollback(recoveryContext); err != nil {
			if errors.Is(err, recovery.ErrUpgradeCommitted) {
				a.mu.Lock()
				a.closing = true
				a.status.Current, a.status.Available = release.Version, Release{}
				a.status.Phase, a.status.Message = "failed", "The update committed. Resolve readiness or cleanup errors and restart the updater to finish recovery."
				a.mu.Unlock()
				return
			}
			slog.Error("update recovery failed", "error", err)
			a.mu.Lock()
			a.closing = true
			a.status.Available = Release{}
			a.status.Phase, a.status.Message = "failed", "Automatic recovery failed. The previous installation was retained. Check the updater logs before restarting."
			a.mu.Unlock()
			return
		}
		cleanOfficialCandidate(a.directory, current.Version, release.Version)
		a.progress("rolled_back", "The update failed. The previous version has been restored.")
		return
	}
	if err := pruneOfficialPlugins(a.directory, current.Version, release.Version); err != nil {
		slog.Warn("could not remove older official plugin snapshots", "error", err)
	}
	a.mu.Lock()
	a.status.Current, a.status.Available = release.Version, Release{}
	a.status.Phase, a.status.Message = "complete", "Piped and installed official plugins were updated successfully."
	a.mu.Unlock()
}

func socketPath(directory string) string { return filepath.Join(directory, ".piped-update.sock") }

func (a *Agent) handler(ctx context.Context) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		if a.ready != nil {
			if err := a.ready(r.Context()); err != nil {
				http.Error(w, "Updater is not ready.", http.StatusServiceUnavailable)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"version": Version})
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		if a.synchronize != nil {
			if err := a.synchronize(r.Context()); err != nil {
				http.Error(w, "Update recovery is pending.", http.StatusServiceUnavailable)
				return
			}
		}
		if err := a.check(r.Context()); err != nil {
			http.Error(w, "Release check unavailable.", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(a.snapshot())
	})
	mux.HandleFunc("POST /start", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Version string `json:"version"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil || decoder.Decode(new(any)) != io.EOF {
			http.Error(w, "Invalid update request.", http.StatusBadRequest)
			return
		}
		if !a.start(ctx, request.Version) {
			http.Error(w, "Update unavailable or already running.", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

// Serve uses a private Unix socket shared with Piped. The application container
// never receives Docker access. A second updater cannot unlink an active socket.
func (a *Agent) serveTarget(ctx context.Context, directory string, start func() error) (result error) {
	info, err := os.Stat(directory)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("updater data directory must be private (0700)")
	}
	lock, err := os.OpenFile(filepath.Join(directory, ".piped-update.lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600) // #nosec G304 -- Fixed lock name in a verified private directory; symlinks are rejected.
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("another Piped updater is already running")
	}
	// Holding the process lock proves any leftover socket belongs to a dead agent.
	if info, err := os.Lstat(socketPath(directory)); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("updater socket path is not a socket")
		}
		if err := os.Remove(socketPath(directory)); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", socketPath(directory))
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(socketPath(directory), 0600); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, a.deployment.Close()) }()
	if err := start(); err != nil {
		return err
	}
	server := &http.Server{Handler: a.handler(ctx), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 4096}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = server.Close()
	})
	defer func() {
		// Serialize admission closure with wg.Go before waiting for workers.
		a.mu.Lock()
		a.closing = true
		a.mu.Unlock()
		_ = server.Close()
		if !stop() {
			<-done
		}
		a.wg.Wait()
	}()
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
