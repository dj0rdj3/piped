package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"piped/internal/capacity"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type updatePermissionError struct{ message string }

func (e *updatePermissionError) Error() string { return e.message }

var (
	errBinaryPermissions    = &updatePermissionError{"One-click updates are blocked by executable permissions. Keep the Piped executable a regular file with mode 755; group or other write access is unsafe."}
	errExecutableAccess     = &updatePermissionError{"One-click updates are blocked by executable access permissions. Piped must be able to read and execute its installed binary and traverse its parent directories."}
	errDirectoryPermissions = &updatePermissionError{"One-click updates are blocked by installation directory permissions. Use a dedicated directory with mode 755, owned by the UID:GID running Piped."}
	errDirectoryNotWritable = &updatePermissionError{"One-click updates are blocked because Piped cannot write to its installation directory. Give the UID:GID running Piped ownership of its dedicated installation directory and ensure the filesystem is writable."}
)

type nativeDeployment struct {
	binary            string
	args              []string
	env               []string
	health            string
	host              string
	client            *http.Client
	download          *http.Client
	mu                sync.Mutex
	process           *exec.Cmd
	done              chan struct{}
	previous          string
	staged            string
	pending           string
	refresh           context.CancelCauseFunc
	supervisorVersion string
	dataDirectory     string
	preparation       *nativePreparation
	checkpointRunner  func(context.Context, string, ...string) ([]byte, error)
}

type nativePreparation struct {
	binary, staged, pending os.FileInfo
}

// Supervise runs the server as a child of the same executable. Keeping the
// supervisor alive makes replacement and recovery independent of server startup.
func Supervise(ctx context.Context, binary, directory, listen string, args []string) error {
	return superviseNative(ctx, binary, directory, listen, args, syscall.Exec)
}

// The process boundary is explicit so failure tests can reject an unsuccessful
// exec without replacing the test runner or exporting internal control APIs.
func superviseNative(ctx context.Context, binary, directory, listen string, args []string, restart func(string, []string, []string) error) error {
	path, err := filepath.EvalSymlinks(binary)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	host, port, err := netSplitListen(listen)
	if err != nil {
		return err
	}
	target := &nativeDeployment{binary: path, args: args, env: append(os.Environ(), "PIPED_UPDATE_CHILD=1"),
		supervisorVersion: Version, dataDirectory: directory,
		health: "http://" + net.JoinHostPort(host, port) + "/api/ready", host: listen,
		client:   healthClient(),
		download: downloadClient(),
		previous: path + ".previous", staged: path + ".next", pending: path + ".update-pending"}
	agent := newAgent(target, directory)
	// Bind before starting or recovering a child: never run two supervisors.
	err = agent.runNative(ctx, directory, target)
	if !errors.Is(err, errNativeRefresh) || ctx.Err() != nil {
		return err
	}
	if err := restart(path, append([]string{path}, args...), os.Environ()); err == nil {
		return nil // A successful real exec never returns.
	} else {
		// Exec can fail after all old workers and the server have stopped. Keep
		// the recovery intent and restore the old executable before resuming it.
		recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateMaintenanceTimeout)
		defer cancel()
		if recoveryErr := target.rollbackNativeHandoff(recovery); recoveryErr != nil {
			return errors.Join(err, recoveryErr)
		}
		state, stateErr := target.handoffState()
		if stateErr != nil || state.Previous != Version {
			return errors.Join(err, errors.New("native supervisor recovery requires restarting Piped"))
		}
		return superviseNative(ctx, path, directory, listen, args, restart)
	}
}

func netSplitListen(listen string) (string, string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || host == "" || port == "" {
		return "", "", errors.New("invalid updater listener")
	}
	if host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	if host == "::" {
		host = "::1"
	}
	return host, port, nil
}

func (a *Agent) runNative(ctx context.Context, directory string, target *nativeDeployment) error {
	managed, cancel := context.WithCancelCause(ctx)
	target.refresh = cancel
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-managed.Done():
				return
			case <-ticker.C:
				a.mu.Lock()
				busy := a.busy
				a.mu.Unlock()
				target.mu.Lock()
				done := target.done
				target.mu.Unlock()
				if !busy && done != nil {
					select {
					case <-done:
						cancel(errors.New("Piped server stopped"))
						return
					default:
					}
				}
			}
		}
	}()
	defer func() { cancel(nil); <-monitorDone }()
	// The socket is held for the entire supervisor lifetime, including recovery.
	err := a.serveTarget(managed, directory, func() error {
		a.mu.Lock()
		a.busy = true
		a.mu.Unlock()
		defer func() {
			a.mu.Lock()
			a.busy = false
			a.mu.Unlock()
		}()
		if resumed, err := target.resumeNativeHandoff(managed, a, directory); resumed || err != nil {
			return err
		}
		if _, err := os.Lstat(target.pending); err == nil {
			previous, err := binaryMetadata(managed, target.previous)
			if err != nil {
				return err
			}
			if previous.Version != target.supervisorVersion {
				current, err := target.Current(managed)
				if err != nil {
					return err
				}
				if current.Version != target.supervisorVersion {
					return errors.New("interrupted native update does not match the running supervisor")
				}
				journal, err := target.checkpointJournal()
				if err != nil {
					return err
				}
				if journal.Format == 0 && current.Schema != previous.Schema || journal.Format != 0 && (journal.Source != previous || journal.Target != current) {
					return errors.New("interrupted native update differs from its verified source and candidate")
				}
				// Persist the supervisor rollback before restore retires the ordinary
				// pending marker. A second interruption must still reload old code.
				state := nativeHandoff{Format: 1, Candidate: current.Version, Previous: previous.Version, Schema: current.Schema, SourceSchema: previous.Schema, Checkpoint: journal.Checkpoint, Phase: "rollback"}
				if err := target.saveHandoff(state); err != nil {
					return err
				}
				_, err = target.resumeNativeHandoff(managed, a, directory)
				return err
			}
			if err := target.restore(managed); err != nil {
				return fmt.Errorf("recover interrupted update: %w", err)
			}
			journal, err := target.checkpointJournal()
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if journal.Checkpoint != "" {
				if err := target.Start(managed); err != nil {
					return err
				}
				if err := target.waitNativeReady(managed, journal.Source.Version); err != nil {
					return err
				}
				if err := target.commitCheckpoint(managed, journal.Source.Version); err != nil {
					return err
				}
				if err := removeJournal(target.pending); err != nil {
					return err
				}
				a.progress("rolled_back", "Recovered the previous database and executable after an interrupted update.")
				return nil
			}
			a.progress("rolled_back", "Recovered the previous executable after an interrupted update.")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		} else if err := os.Remove(target.staged); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return target.Start(managed)
	})
	if err == nil && ctx.Err() == nil {
		return context.Cause(managed)
	}
	return err
}

func (n *nativeDeployment) Current(ctx context.Context) (Metadata, error) {
	metadata, err := binaryMetadata(ctx, n.binary)
	if errors.Is(err, os.ErrPermission) {
		err = errExecutableAccess
	}
	var permission *updatePermissionError
	if errors.As(err, &permission) {
		metadata.Version = n.supervisorVersion
	}
	if err == nil {
		err = nativeDirectoryPermissions(filepath.Dir(n.binary))
	}
	return metadata, err
}

func nativeDirectoryPermissions(path string) error {
	directory, err := os.Lstat(path) // #nosec G703 -- Fixed parent of the operator-selected executable; HTTP requests cannot supply this path.
	if err != nil {
		return err
	}
	if !directory.IsDir() || directory.Mode().Perm()&0022 != 0 {
		return errDirectoryPermissions
	}
	if err := unix.Faccessat(unix.AT_FDCWD, path, unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
		return errDirectoryNotWritable
	}
	return nil
}

func binaryMetadata(ctx context.Context, binary string) (Metadata, error) {
	info, err := os.Lstat(binary) // #nosec G703 -- Operator-selected executable or fixed updater sibling; HTTP requests cannot supply filesystem paths.
	if err != nil {
		return Metadata{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return Metadata{}, errBinaryPermissions
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// The path is the fixed installation or its checksum-verified candidate.
	command := exec.CommandContext(bounded, binary, "version") // #nosec G204 G702 -- Fixed operator-selected executable or checksum-verified official release, with fixed argv and no shell.
	command.Env = []string{"PATH=/usr/bin:/bin"}
	output := &metadataOutput{}
	command.Stdout = output
	command.WaitDelay = time.Second
	if err := command.Run(); err != nil {
		return Metadata{}, err
	}
	var metadata Metadata
	if err := json.Unmarshal(output.buffer.Bytes(), &metadata); err != nil {
		return Metadata{}, err
	}
	return metadata, metadata.validate()
}

type metadataOutput struct{ buffer bytes.Buffer }

func (o *metadataOutput) Write(data []byte) (int, error) {
	if len(data) > 4096-o.buffer.Len() {
		return 0, errors.New("release metadata exceeds 4096 bytes")
	}
	return o.buffer.Write(data)
}

func (n *nativeDeployment) Prepare(ctx context.Context, release Release, current Metadata) (result error) {
	for _, name := range []string{n.pending, n.binary + ".update-handoff"} {
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return errors.New("native update recovery is pending; restart Piped before updating")
		}
	}
	manifest, err := releaseProof(ctx, release.Version)
	if err != nil {
		return err
	}
	if err := nativeDirectoryPermissions(filepath.Dir(n.binary)); err != nil {
		return err
	}
	info, err := os.Lstat(n.binary)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return errors.New("binary must be a regular file without group/world write permission")
	}
	if _, err := n.checkpointRun(ctx, n.binary, "--action", "preflight"); err != nil {
		return errors.New("checkpoint storage preflight failed; check database access, plugin files and free capacity")
	}
	data, err := verifiedAsset(ctx, n.download, release.Version, "piped-"+runtime.GOARCH, 256<<20)
	if err != nil {
		return err
	}
	if err := capacity.RequireSpace(ctx, filepath.Dir(n.staged), uint64(len(data))); err != nil {
		return err
	}
	if err := writeExclusive(n.staged, data, 0700); err != nil {
		return err
	}
	defer func() {
		if result != nil {
			_ = os.Remove(n.staged)
		}
	}()
	metadata, err := binaryMetadata(ctx, n.staged)
	if err != nil {
		return err
	}
	if metadata.Version != release.Version {
		return errors.New("release version does not match the selected update")
	}
	if metadata.Schema != manifest.Schema {
		return errors.New("candidate schema differs from its authenticated release")
	}
	if err = os.Chmod(n.staged, info.Mode().Perm()); err != nil {
		return err
	}
	// A hard link keeps the exact running executable available without a gap.
	if err = os.Remove(n.previous); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = os.Link(n.binary, n.previous); err != nil {
		return err
	}
	journal, _ := json.Marshal(nativeJournal{Format: 1, Source: current, Target: metadata})
	if err := writeExclusive(n.pending, journal, 0600); err != nil {
		return err
	}
	staged, err := os.Lstat(n.staged)
	if err != nil {
		return err
	}
	pending, err := os.Lstat(n.pending)
	if err != nil {
		return err
	}
	n.preparation = &nativePreparation{binary: info, staged: staged, pending: pending}
	return nil
}

// Abort applies only to this process's completed preflight. Never use rollback:
// the original server is still running and must not be interrupted.
func (n *nativeDeployment) Abort(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n.preparation == nil {
		return nil
	}
	for _, file := range []struct {
		path string
		info os.FileInfo
	}{{n.binary, n.preparation.binary}, {n.previous, n.preparation.binary}, {n.pending, n.preparation.pending}, {n.staged, n.preparation.staged}} {
		current, err := os.Lstat(file.path)
		if file.path == n.staged && errors.Is(err, os.ErrNotExist) {
			continue // A previous abort may have removed staging before failing sync.
		}
		if err != nil {
			return err
		}
		if !os.SameFile(current, file.info) || current.Mode() != file.info.Mode() || current.Size() != file.info.Size() || !current.ModTime().Equal(file.info.ModTime()) {
			return errors.New("prepared native update changed; retaining recovery state")
		}
	}
	if err := os.Remove(n.staged); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := syncDirectory(filepath.Dir(n.binary)); err != nil {
		return err
	}
	if err := removeJournal(n.pending); err != nil {
		return err
	}
	n.preparation = nil
	return nil
}

func writeExclusive(path string, data []byte, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) // #nosec G304 -- Fixed updater paths in the operator-selected installation directory; exclusive creation rejects symlinks.
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		_ = os.Remove(path)
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func syncDirectory(path string) error {
	directory, err := os.Open(path) // #nosec G304 -- Parent of fixed updater paths, selected by the operator.
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func (n *nativeDeployment) Start(ctx context.Context) error {
	if _, _, err := n.activeCheckpointStatus(ctx); err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.process != nil {
		return errors.New("server is already running")
	}
	command := exec.Command(n.binary, n.args...) // #nosec G204 -- Fixed operator-selected binary and its original operator argv; no shell or HTTP-provided arguments.
	command.Env, command.Stdin, command.Stdout, command.Stderr = n.env, os.Stdin, os.Stdout, os.Stderr
	command.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	started, done := make(chan error, 1), make(chan struct{})
	go func() {
		// Linux binds Pdeathsig to the creating OS thread. Keep that thread
		// alive until Wait returns so ordinary Go thread retirement cannot
		// accidentally terminate a healthy server.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		if err := command.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		_ = command.Wait()
	}()
	if err := <-started; err != nil {
		<-done
		return err
	}
	n.process, n.done = command, done
	return nil
}

func (n *nativeDeployment) Stop(ctx context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.process == nil {
		return nil
	}
	if err := n.process.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	select {
	case <-n.done:
		n.process = nil
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("server did not finish graceful shutdown")
	}
}

func (n *nativeDeployment) Replace(context.Context) error {
	if err := os.Rename(n.staged, n.binary); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(n.binary))
}

func (n *nativeDeployment) Healthy(ctx context.Context, version string) error {
	if err := n.waitNativeReady(ctx, version); err != nil {
		return err
	}
	if n.refresh != nil && version != n.supervisorVersion {
		if err := n.prepareNativeHandoff(ctx, version); err != nil {
			return err
		}
		n.refresh(errNativeRefresh)
		return errNativeRefresh
	}
	if err := n.commitCheckpoint(ctx, version); err != nil {
		return err
	}
	return removeJournal(n.pending)
}

func (n *nativeDeployment) waitNativeReady(ctx context.Context, version string) error {
	bounded, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, checkpoint, err := n.activeCheckpointStatus(bounded)
	if err != nil {
		return err
	}
	probe := checkpoint.ID
	if checkpoint.Phase == "committed" || checkpoint.Phase == "rolled_back" {
		probe = ""
	}
	return waitReady(bounded, func() bool {
		select {
		case <-n.done:
			cancel()
			return false
		default:
		}
		return probeReady(bounded, n.client, n.health, n.host, version, probe) == nil
	})
}

// Healthcheck is usable in scratch images; no shell or external HTTP client is needed.
func Healthcheck(ctx context.Context, listen, version string) error {
	return HealthcheckWithProbe(ctx, listen, version, "")
}

// HealthcheckWithProbe checks candidate readiness without opening ordinary
// clients before the coordinated application/updater commit.
func HealthcheckWithProbe(ctx context.Context, listen, version, probe string) error {
	host, port, err := netSplitListen(listen)
	if err != nil {
		return err
	}
	return probeReady(ctx, healthClient(), "http://"+net.JoinHostPort(host, port)+"/api/ready", listen, version, probe)
}

func healthClient() *http.Client {
	return &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func probeReady(ctx context.Context, client *http.Client, target, host, version, probe string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	request.Host = host
	if probe != "" {
		request.Header.Set("X-Piped-Upgrade-Probe", probe)
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	var status struct {
		Version string `json:"version"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&status) != nil || status.Version != version {
		return errors.New("Piped is not ready")
	}
	return nil
}

func waitReady(ctx context.Context, probe func() bool) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if probe() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (n *nativeDeployment) restore(ctx context.Context) error {
	if err := n.restoreCheckpoint(ctx); err != nil {
		return err
	}
	// Keep the backup linked throughout recovery: another interruption must
	// leave enough information to repeat the same operation safely.
	if err := os.Remove(n.staged); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Link(n.previous, n.staged); err != nil {
		return err
	}
	if err := os.Rename(n.staged, n.binary); err != nil {
		return err
	}
	// rename is a no-op when both names already refer to the same inode.
	if err := os.Remove(n.staged); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Persist restoration before retiring the intent that makes it repeatable.
	if err := syncDirectory(filepath.Dir(n.binary)); err != nil {
		return err
	}
	journal, err := n.checkpointJournal()
	if err == nil && journal.Format != 0 && journal.Checkpoint != "" {
		return nil // Retain authority until the restored application is ready.
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return removeJournal(n.pending)
}

func removeJournal(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func (n *nativeDeployment) Rollback(ctx context.Context) error {
	if err := n.beginCheckpointRollback(ctx); err != nil {
		return err
	}
	if err := n.Stop(ctx); err != nil {
		return err
	}
	if err := n.restore(ctx); err != nil {
		return err
	}
	metadata, err := n.Current(ctx)
	if err != nil {
		return err
	}
	if err := n.Start(ctx); err != nil {
		return err
	}
	if err := n.Healthy(ctx, metadata.Version); err != nil {
		return err
	}
	state, err := n.handoffState()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if state.Previous != metadata.Version {
		return errors.New("native supervisor rollback does not match the retained executable")
	}
	return removeJournal(n.binary + ".update-handoff")
}

func (n *nativeDeployment) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	return n.Stop(ctx)
}
