package execution

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"piped/internal/secrets"
	"piped/internal/store"
)

// An owned SSH peer negotiates the real wire protocol but runs no commands.
// Faults are server refusals, missing acknowledgements, and disconnects.
type sshProtocolFixture struct {
	listener    net.Listener
	signer      ssh.Signer
	stage       chan struct{}
	failures    chan error
	mu          sync.Mutex
	connections []net.Conn
	workers     sync.WaitGroup
}

func newSSHProtocolFixture(t *testing.T, scenario string) *sshProtocolFixture {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &sshProtocolFixture{listener: listener, signer: signer, stage: make(chan struct{}, 1), failures: make(chan error, 8)}
	config := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, value []byte) (*ssh.Permissions, error) {
		if string(value) != "fixture-ssh-secret" || scenario == "authentication refused" {
			return nil, errors.New("fixture authentication refused")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	fixture.workers.Add(1)
	go func() {
		defer fixture.workers.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			fixture.mu.Lock()
			fixture.connections = append(fixture.connections, conn)
			fixture.mu.Unlock()
			fixture.workers.Add(1)
			go func() {
				defer fixture.workers.Done()
				defer conn.Close()
				transport, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				defer transport.Close()
				go ssh.DiscardRequests(requests)
				sessions := 0
				for incoming := range channels {
					sessions++
					if scenario == "session refused" || scenario == "cleanup session refused" && sessions > 1 {
						incoming.Reject(ssh.Prohibited, "fixture session refusal")
						continue
					}
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					fixture.workers.Add(1)
					go func(cleanup bool) {
						defer fixture.workers.Done()
						defer channel.Close()
						for request := range requests {
							switch request.Type {
							case "pty-req":
								request.Reply(scenario != "pty refused", nil)
							case "exec":
								if cleanup {
									request.Reply(false, nil)
									continue
								}
								if scenario == "command refused" {
									request.Reply(false, nil)
									continue
								}
								request.Reply(true, nil)
								var payload struct{ Command string }
								if ssh.Unmarshal(request.Payload, &payload) != nil {
									fixture.failures <- errors.New("invalid fixture exec frame")
									return
								}
								marker := regexp.MustCompile(`piped-[0-9a-f]{32}`).FindString(payload.Command)
								if marker == "" {
									fixture.failures <- errors.New("missing fixture supervisor marker")
									return
								}
								if strings.Contains(scenario, "before ready") {
									fixture.stage <- struct{}{}
									continue
								}
								if strings.Contains(scenario, "before start") {
									if _, err := fmt.Fprintf(channel, "\x1e%s:ready\x1f", marker); err != nil {
										return
									}
									reader := bufio.NewReader(channel)
									name, err := reader.ReadString('\n')
									if err != nil {
										return
									}
									count, err := reader.ReadString('\n')
									if err != nil {
										return
									}
									data, err := reader.ReadString('\n')
									if err != nil {
										return
									}
									if name != "TOKEN\n" || count != "1\n" || data != base64.StdEncoding.EncodeToString([]byte("fixture-secret"))+"\n" {
										fixture.failures <- errors.New("environment transport changed its bounded frame")
										return
									}
									fixture.stage <- struct{}{}
									continue
								}
								if _, err := fmt.Fprintf(channel, "\x1e%s:4242\x1f", marker); err != nil {
									return
								}
							default:
								request.Reply(false, nil)
							}
						}
					}(sessions > 1)
				}
			}()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		fixture.mu.Lock()
		for _, conn := range fixture.connections {
			conn.Close()
		}
		fixture.mu.Unlock()
		fixture.workers.Wait()
		close(fixture.failures)
		for err := range fixture.failures {
			t.Error(err)
		}
	})
	return fixture
}

func TestSSHPeerRefusalsAndMissingEnvironmentAcknowledgementsFailClosed(t *testing.T) {
	for _, scenario := range []string{"authentication refused", "session refused", "pty refused", "command refused", "cancel before ready", "timeout before ready", "cancel before start", "timeout before start", "cleanup session refused", "cleanup command refused"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t, "sequential", false)
			server := newSSHProtocolFixture(t, scenario)
			_, portText, _ := net.SplitHostPort(server.listener.Addr().String())
			port, err := strconv.Atoi(portText)
			if err != nil {
				t.Fatal(err)
			}
			host := f.hosts[0]
			host.Port = port
			host, err = f.db.SaveHost(context.Background(), f.actor, host, nil, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.db.ApproveHostKey(context.Background(), f.actor, host.ID, host.Address, host.Port, string(ssh.MarshalAuthorizedKey(server.signer.PublicKey()))); err != nil {
				t.Fatal(err)
			}
			c := store.Connection{Host: host, Password: f.vault.Seal("host:"+host.ID+":password", []byte("fixture-ssh-secret"))}
			if strings.Contains(scenario, "before ") {
				c.Environment = []secrets.Variable{{Name: "TOKEN", Value: []byte("fixture-secret")}}
			}
			watchdog, stopWatchdog := context.WithTimeout(context.Background(), 12*time.Second)
			defer stopWatchdog()
			ctx, cancel := context.WithCancel(watchdog)
			defer cancel()
			ready := make(chan struct{}, 1)
			done := make(chan error, 1)
			go func() {
				code, err := f.engine.runSSH(ctx, c, "must-not-run", io.Discard, func(io.WriteCloser) { ready <- struct{}{} }, func(ssh.PublicKey) error { return errors.New("unreviewed key") })
				if code != nil && err == nil {
					done <- errors.New("faulty peer reported script success")
					return
				}
				done <- err
			}()
			if strings.HasPrefix(scenario, "cancel ") {
				select {
				case <-server.stage:
					cancel()
				case err := <-done:
					t.Fatal("environment failed before fixture fault", err)
				case <-watchdog.Done():
					t.Fatal("fixture environment phase did not start")
				}
			}
			if strings.HasPrefix(scenario, "cleanup ") {
				select {
				case <-ready:
					cancel()
				case err := <-done:
					t.Fatal("terminal failed before cleanup fixture", err)
				case <-watchdog.Done():
					t.Fatal("fixture terminal did not become ready")
				}
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("SSH refusal or missing acknowledgement reported success")
				}
				if strings.HasPrefix(scenario, "timeout ") && !strings.Contains(err.Error(), "environment initialization timed out") {
					t.Fatal("environment did not use its own bounded initialization deadline", err)
				}
			case <-watchdog.Done():
				t.Fatal("SSH fault did not release worker within watchdog")
			}
			select {
			case <-ready:
				t.Fatal("failed initialization exposed interactive terminal")
			default:
			}
		})
	}
}

type deadlineFailureConnection struct {
	net.Conn
	initial bool
	closed  atomic.Bool
}

func (c *deadlineFailureConnection) SetDeadline(at time.Time) error {
	if c.initial || at.IsZero() {
		return io.ErrClosedPipe
	}
	return c.Conn.SetDeadline(at)
}
func (c *deadlineFailureConnection) Close() error { c.closed.Store(true); return c.Conn.Close() }

func TestSSHDeadlineFailuresCannotPublishReadyTerminal(t *testing.T) {
	for _, initial := range []bool{true, false} {
		t.Run(fmt.Sprint("initial=", initial), func(t *testing.T) {
			f := newFixture(t, "sequential", false)
			server := newSSHProtocolFixture(t, "normal")
			_, text, _ := net.SplitHostPort(server.listener.Addr().String())
			port, err := strconv.Atoi(text)
			if err != nil {
				t.Fatal(err)
			}
			host := f.hosts[0]
			host.Port = port
			host, err = f.db.SaveHost(context.Background(), f.actor, host, nil, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.db.ApproveHostKey(context.Background(), f.actor, host.ID, host.Address, host.Port, string(ssh.MarshalAuthorizedKey(server.signer.PublicKey()))); err != nil {
				t.Fatal(err)
			}
			var connection *deadlineFailureConnection
			f.engine.dialSSH = func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
				if err != nil {
					return nil, err
				}
				connection = &deadlineFailureConnection{Conn: conn, initial: initial}
				return connection, nil
			}
			c := store.Connection{Host: host, Password: f.vault.Seal("host:"+host.ID+":password", []byte("fixture-ssh-secret"))}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			code, err := f.engine.runSSH(ctx, c, "must-not-run", io.Discard, func(io.WriteCloser) { t.Error("failed deadline exposed ready terminal") }, func(ssh.PublicKey) error { return errors.New("unreviewed key") })
			if !errors.Is(err, io.ErrClosedPipe) || code != nil || connection == nil || !connection.closed.Load() {
				t.Fatal("deadline failure retained transport or reported execution", err)
			}
		})
	}
}

func TestSSHRejectsInvalidSudoSecretsBeforeSendingCommands(t *testing.T) {
	for _, scenario := range []string{"corrupt ciphertext", "line break"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t, "sequential", false)
			server := newSSHProtocolFixture(t, "normal")
			_, text, _ := net.SplitHostPort(server.listener.Addr().String())
			port, err := strconv.Atoi(text)
			if err != nil {
				t.Fatal(err)
			}
			host := f.hosts[0]
			host.Port = port
			host, err = f.db.SaveHost(context.Background(), f.actor, host, nil, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.db.ApproveHostKey(context.Background(), f.actor, host.ID, host.Address, host.Port, string(ssh.MarshalAuthorizedKey(server.signer.PublicKey()))); err != nil {
				t.Fatal(err)
			}
			sudo := []byte("corrupt")
			if scenario == "line break" {
				sudo = f.vault.Seal("host:"+host.ID+":sudo-password", []byte("first\nsecond"))
			}
			c := store.Connection{Host: host, RunAsSudo: true, Password: f.vault.Seal("host:"+host.ID+":password", []byte("fixture-ssh-secret")), SudoPassword: sudo}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if code, err := f.engine.runSSH(ctx, c, "must-not-run", io.Discard, func(io.WriteCloser) { t.Error("invalid sudo secret exposed terminal") }, func(ssh.PublicKey) error { return errors.New("unreviewed key") }); code != nil || err == nil {
				t.Fatal("unsafe sudo input accepted", err)
			}
		})
	}
}

func TestSSHHandshakeCancellationClosesBlockedTransport(t *testing.T) {
	f := newFixture(t, "sequential", false)
	local, peer := net.Pipe()
	defer peer.Close()
	banner := make(chan struct{})
	go func() { _, _ = bufio.NewReader(peer).ReadString('\n'); close(banner) }()
	f.engine.dialSSH = func(context.Context, string, string) (net.Conn, error) { return local, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		client, conn, _, err := f.engine.connectSSH(ctx, store.Connection{Host: f.hosts[0]}, ssh.Password("unused"), func(ssh.PublicKey) error { t.Error("stalled handshake requested approval"); return nil })
		if client != nil || conn != nil {
			t.Error("cancelled handshake returned transport")
		}
		done <- err
	}()
	select {
	case <-banner:
		cancel()
	case <-time.After(time.Second):
		t.Fatal("owned peer did not receive handshake banner")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled handshake reported success")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not close blocked SSH transport")
	}
}

func TestSSHCancelledTrustLookupCannotDialNetwork(t *testing.T) {
	f := newFixture(t, "sequential", false)
	f.engine.dialSSH = func(context.Context, string, string) (net.Conn, error) {
		t.Error("cancelled trust lookup dialed network")
		return nil, io.ErrClosedPipe
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if client, conn, _, err := f.engine.connectSSH(ctx, store.Connection{Host: f.hosts[0]}, ssh.Password("unused"), func(ssh.PublicKey) error { return nil }); err == nil || client != nil || conn != nil {
		t.Fatal("cancelled trust lookup returned connection", err)
	}
}

func TestSSHDialFailureCannotCreateClientOrRequestTrust(t *testing.T) {
	f := newFixture(t, "sequential", false)
	calls := 0
	f.engine.dialSSH = func(context.Context, string, string) (net.Conn, error) { calls++; return nil, io.ErrClosedPipe }
	if client, conn, stop, err := f.engine.connectSSH(context.Background(), store.Connection{Host: f.hosts[0]}, ssh.Password("unused"), func(ssh.PublicKey) error { t.Error("dial failure requested trust approval"); return nil }); client != nil || conn != nil || stop != nil || !errors.Is(err, io.ErrClosedPipe) || calls != 1 {
		t.Fatal("failed dial produced transport or retried", calls, err)
	}
}
