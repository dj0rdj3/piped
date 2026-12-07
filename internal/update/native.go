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
	"runtime"
	"sync"
	"syscall"
	"time"
)

type nativeDeployment struct {
	binary   string
	args     []string
	env      []string
	health   string
	host     string
	client   *http.Client
	download *http.Client
	mu       sync.Mutex
	process  *exec.Cmd
	done     chan struct{}
	previous string
	staged   string
	pending  string
}

// Supervise runs the server as a child of the same executable. Keeping the
// supervisor alive makes replacement and recovery independent of server startup.
func Supervise(ctx context.Context, binary, directory, listen string, args []string) error {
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
		health: "http://" + net.JoinHostPort(host, port) + "/api/ready", host: listen,
		client:   healthClient(),
		download: downloadClient(),
		previous: path + ".previous", staged: path + ".next", pending: path + ".update-pending"}
	agent := newAgent(target, directory)
	// Bind before starting or recovering a child: never run two supervisors.
	return agent.runNative(ctx, directory, target)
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
		if _, err := os.Lstat(target.pending); err == nil {
			if err := target.restore(); err != nil {
				return fmt.Errorf("recover interrupted update: %w", err)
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
	return binaryMetadata(ctx, n.binary)
}

func binaryMetadata(ctx context.Context, binary string) (Metadata, error) {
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
	info, err := os.Lstat(n.binary)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return errors.New("binary must be a regular file without group/world write permission")
	}
	data, err := verifiedAsset(ctx, n.download, release.Version, "piped-"+runtime.GOARCH, 256<<20)
	if err != nil {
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
	if metadata.Schema != current.Schema {
		return ErrManualUpgrade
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
	return writeExclusive(n.pending, []byte(release.Version), 0600)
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

func (n *nativeDeployment) Start(context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.process != nil {
		return errors.New("server is already running")
	}
	command := exec.Command(n.binary, n.args...) // #nosec G204 -- Fixed operator-selected binary and its original operator argv; no shell or HTTP-provided arguments.
	command.Env, command.Stdin, command.Stdout, command.Stderr = n.env, os.Stdin, os.Stdout, os.Stderr
	if err := command.Start(); err != nil {
		return err
	}
	n.process, n.done = command, make(chan struct{})
	done := n.done
	go func() { _ = command.Wait(); close(done) }()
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
	bounded, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := waitReady(bounded, func() bool {
		return probeReady(bounded, n.client, n.health, n.host, version) == nil
	}); err != nil {
		return err
	}
	return removeJournal(n.pending)
}

// Healthcheck is usable in scratch images; no shell or external HTTP client is needed.
func Healthcheck(ctx context.Context, listen, version string) error {
	host, port, err := netSplitListen(listen)
	if err != nil {
		return err
	}
	return probeReady(ctx, healthClient(), "http://"+net.JoinHostPort(host, port)+"/api/ready", listen, version)
}

func healthClient() *http.Client {
	return &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func probeReady(ctx context.Context, client *http.Client, target, host, version string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	request.Host = host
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

func (n *nativeDeployment) restore() error {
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
	return removeJournal(n.pending)
}

func removeJournal(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func (n *nativeDeployment) Rollback(ctx context.Context) error {
	if err := n.Stop(ctx); err != nil {
		return err
	}
	if err := n.restore(); err != nil {
		return err
	}
	metadata, err := n.Current(ctx)
	if err != nil {
		return err
	}
	if err := n.Start(ctx); err != nil {
		return err
	}
	return n.Healthy(ctx, metadata.Version)
}

func (n *nativeDeployment) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	return n.Stop(ctx)
}
