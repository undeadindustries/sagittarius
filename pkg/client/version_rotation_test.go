//go:build !windows

package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func TestNormalizeBuildVersionAndCompatibility(t *testing.T) {
	normTests := []struct {
		raw  string
		want string
	}{
		{raw: "v0.29.7", want: "v0.29.7"},
		{raw: "v0.29.7-37-ga174d2a-dirty (commit a174d2a, built 2026-12-04T00:00:00Z)", want: "v0.29.7-37-ga174d2a-dirty"},
		{raw: "sagittarius v0.30.0 (commit 1234567, built unknown)\n", want: "v0.30.0"},
		{raw: "  dev  ", want: "dev"},
	}
	for _, tt := range normTests {
		if got := NormalizeBuildVersion(tt.raw); got != tt.want {
			t.Errorf("NormalizeBuildVersion(%q) = %q, want %q", tt.raw, got, tt.want)
		}
	}

	compatTests := []struct {
		name   string
		client string
		daemon string
		want   bool
	}{
		{
			name:   "desktop bare describe matches daemon full version.String",
			client: "v0.29.7-37-ga174d2a-dirty",
			daemon: "v0.29.7-37-ga174d2a-dirty (commit a174d2a, built 2026-12-04T00:00:00Z)",
			want:   true,
		},
		{
			name:   "dev client never triggers skew rotation",
			client: "dev",
			daemon: "v0.29.7 (commit fb7f571, built 2026-11-28T00:00:00Z)",
			want:   true,
		},
		{
			name:   "dev daemon never triggers skew rotation",
			client: "v0.30.0",
			daemon: "dev",
			want:   true,
		},
		{
			name:   "different release tags mismatch",
			client: "v0.30.0",
			daemon: "v0.29.7 (commit fb7f571, built 2026-11-28T00:00:00Z)",
			want:   false,
		},
	}
	for _, tt := range compatTests {
		t.Run(tt.name, func(t *testing.T) {
			if got := VersionsCompatible(tt.client, tt.daemon); got != tt.want {
				t.Fatalf("VersionsCompatible(%q, %q) = %v, want %v", tt.client, tt.daemon, got, tt.want)
			}
		})
	}
}

type fakeDaemonState struct {
	version        string
	activeTurns    int
	restartPending bool
	whenIdleCalls  atomic.Int32
	immediateCalls atomic.Int32
}

func startInProcessFakeDaemon(t *testing.T, sockPath string, st *fakeDaemonState) {
	t.Helper()
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen(%s): %v", sockPath, err)
	}
	stopOnce := make(chan struct{})
	closed := atomic.Bool{}
	shutdown := func() {
		if closed.Swap(true) {
			return
		}
		close(stopOnce)
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}
	t.Cleanup(shutdown)

	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go func(nc net.Conn) {
				conn := jsonrpc.New(nc)
				conn.Handle(protocol.MethodInitialize, func(_ context.Context, _ json.RawMessage) (any, error) {
					return protocol.InitializeResult{
						ProtocolVersion: protocol.ProtocolVersion,
						Daemon: protocol.DaemonDescriptor{
							Version:        st.version,
							PID:            os.Getpid() + 100000, // distinct from test process PID
							ActiveTurns:    st.activeTurns,
							RestartPending: st.restartPending,
						},
						HostOS:   "darwin",
						HostArch: "arm64",
					}, nil
				})
				conn.Handle(protocol.MethodDaemonInfo, func(_ context.Context, _ json.RawMessage) (any, error) {
					return protocol.DaemonDescriptor{
						Version:        st.version,
						PID:            os.Getpid() + 100000,
						ActiveTurns:    st.activeTurns,
						RestartPending: st.restartPending,
					}, nil
				})
				conn.Handle(protocol.MethodDaemonShutdown, func(_ context.Context, params json.RawMessage) (any, error) {
					var p protocol.DaemonShutdownParams
					_ = json.Unmarshal(params, &p)
					if p.WhenIdle {
						st.whenIdleCalls.Add(1)
						if st.activeTurns > 0 {
							return protocol.DaemonShutdownResult{ShuttingDown: false, RestartPending: true}, nil
						}
					} else {
						st.immediateCalls.Add(1)
					}
					go func() {
						time.Sleep(10 * time.Millisecond)
						shutdown()
						_ = conn.Close()
					}()
					return protocol.DaemonShutdownResult{ShuttingDown: true}, nil
				})
				go func() {
					<-stopOnce
					_ = conn.Close()
				}()
				_ = conn.Serve(context.Background())
			}(raw)
		}
	}()
}

func shortTempSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sag-rot-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "d.sock")
}

func writeFakeDaemonCLIScript(t *testing.T, cliVersion string) string {
	t.Helper()
	testExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	binPath := filepath.Join(t.TempDir(), "sagittarius")
	script := fmt.Sprintf(
		"if [ \"$1\" = %q ]; then echo %d; exit 0; fi\n"+
			"if [ \"$1\" = \"--version\" ]; then echo %q; exit 0; fi\n"+
			"if [ \"$1\" = \"daemon\" ] && [ \"$2\" = \"--socket\" ]; then\n"+
			"  MOCK_DAEMON_VERSION=%q exec %q -test.run=^TestHelperMockDaemonProcess$ -- \"$3\"\n"+
			"fi\nexit 2\n",
		DaemonProtocolFlag, protocol.ProtocolVersion, cliVersion, cliVersion, testExe,
	)
	writeExec(t, binPath, script)
	return binPath
}

// TestHelperMockDaemonProcess serves Protocol v2 on the socket passed after "--"
// when spawned by writeFakeDaemonCLIScript; during normal `go test` runs it is a no-op.
func TestHelperMockDaemonProcess(t *testing.T) {
	ver := os.Getenv("MOCK_DAEMON_VERSION")
	if ver == "" {
		return
	}
	var sockPath string
	for i, a := range os.Args {
		if a == "--" && i+1 < len(os.Args) {
			sockPath = os.Args[i+1]
			break
		}
	}
	if sockPath == "" {
		return
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		os.Exit(1)
	}
	done := make(chan struct{})
	go func() {
		// Safety self-exit so an orphaned test helper can never linger.
		select {
		case <-time.After(15 * time.Second):
			_ = ln.Close()
			_ = os.Remove(sockPath)
			os.Exit(0)
		case <-done:
		}
	}()
	for {
		raw, err := ln.Accept()
		if err != nil {
			return
		}
		go func(nc net.Conn) {
			conn := jsonrpc.New(nc)
			conn.Handle(protocol.MethodInitialize, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.InitializeResult{
					ProtocolVersion: protocol.ProtocolVersion,
					Daemon: protocol.DaemonDescriptor{
						Version: ver,
						PID:     os.Getpid(),
					},
					HostOS:   "darwin",
					HostArch: "arm64",
				}, nil
			})
			conn.Handle(protocol.MethodDaemonInfo, func(_ context.Context, _ json.RawMessage) (any, error) {
				return protocol.DaemonDescriptor{Version: ver, PID: os.Getpid()}, nil
			})
			conn.Handle(protocol.MethodDaemonShutdown, func(_ context.Context, _ json.RawMessage) (any, error) {
				go func() {
					time.Sleep(10 * time.Millisecond)
					close(done)
					_ = ln.Close()
					_ = os.Remove(sockPath)
					_ = conn.Close()
				}()
				return protocol.DaemonShutdownResult{ShuttingDown: true}, nil
			})
			_ = conn.Serve(context.Background())
		}(raw)
	}
}

func TestDialOrStartDaemonRotatesIdleMismatchedDaemonOnce(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	sockPath := shortTempSocket(t)
	oldState := &fakeDaemonState{version: "v0.29.0 (commit aaa1111, built unknown)"}
	startInProcessFakeDaemon(t, sockPath, oldState)

	newCLI := writeFakeDaemonCLIScript(t, "v0.30.0")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cli, initRes, err := DialOrStartDaemon(ctx, DialOptions{
		SocketPath:    sockPath,
		BinaryPath:    newCLI,
		ClientName:    "sagittarius-desktop",
		ClientVersion: "v0.30.0",
		AutoSpawn:     true,
		Timeout:       5 * time.Second,
	})
	if err != nil {
		t.Fatalf("DialOrStartDaemon: %v", err)
	}
	defer func() {
		_, _ = cli.DaemonShutdown(context.Background(), false)
		_ = cli.Close()
	}()

	if got := NormalizeBuildVersion(initRes.Daemon.Version); got != "v0.30.0" {
		t.Fatalf("daemon version after rotation = %q, want v0.30.0", got)
	}
	if oldState.immediateCalls.Load() != 1 {
		t.Fatalf("old daemon immediate shutdown calls = %d, want 1", oldState.immediateCalls.Load())
	}
}

func TestDialOrStartDaemonRespectsActiveTurnsPreserveFlagAndMatchingCLI(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	t.Run("active turns schedule when-idle instead of killing", func(t *testing.T) {
		sockPath := shortTempSocket(t)
		busyState := &fakeDaemonState{version: "v0.29.0", activeTurns: 2}
		startInProcessFakeDaemon(t, sockPath, busyState)
		newCLI := writeFakeDaemonCLIScript(t, "v0.30.0")

		cli, initRes, err := DialOrStartDaemon(context.Background(), DialOptions{
			SocketPath:    sockPath,
			BinaryPath:    newCLI,
			ClientVersion: "v0.30.0",
			AutoSpawn:     true,
		})
		if err != nil {
			t.Fatalf("DialOrStartDaemon: %v", err)
		}
		defer func() { _ = cli.Close() }()

		if initRes.Daemon.Version != "v0.29.0" {
			t.Fatalf("expected busy v0.29.0 daemon to stay active, got %q", initRes.Daemon.Version)
		}
		if busyState.whenIdleCalls.Load() != 1 || busyState.immediateCalls.Load() != 0 {
			t.Fatalf("shutdown calls: whenIdle=%d immediate=%d, want 1 and 0",
				busyState.whenIdleCalls.Load(), busyState.immediateCalls.Load())
		}
	})

	t.Run("PreserveLiveSession skips rotation", func(t *testing.T) {
		sockPath := shortTempSocket(t)
		handOffState := &fakeDaemonState{version: "v0.29.0", activeTurns: 0}
		startInProcessFakeDaemon(t, sockPath, handOffState)
		newCLI := writeFakeDaemonCLIScript(t, "v0.30.0")

		cli, initRes, err := DialOrStartDaemon(context.Background(), DialOptions{
			SocketPath:          sockPath,
			BinaryPath:          newCLI,
			ClientVersion:       "v0.30.0",
			AutoSpawn:           true,
			PreserveLiveSession: true,
		})
		if err != nil {
			t.Fatalf("DialOrStartDaemon: %v", err)
		}
		defer func() { _ = cli.Close() }()

		if initRes.Daemon.Version != "v0.29.0" || handOffState.immediateCalls.Load() != 0 {
			t.Fatalf("expected hand-off daemon preserved, got ver=%q immediate=%d",
				initRes.Daemon.Version, handOffState.immediateCalls.Load())
		}
	})

	t.Run("candidate CLI matching old daemon prevents useless restart", func(t *testing.T) {
		sockPath := shortTempSocket(t)
		sameState := &fakeDaemonState{version: "v0.29.0", activeTurns: 0}
		startInProcessFakeDaemon(t, sockPath, sameState)
		sameCLI := writeFakeDaemonCLIScript(t, "v0.29.0")

		cli, initRes, err := DialOrStartDaemon(context.Background(), DialOptions{
			SocketPath:    sockPath,
			BinaryPath:    sameCLI,
			ClientVersion: "v0.30.0",
			AutoSpawn:     true,
		})
		if err != nil {
			t.Fatalf("DialOrStartDaemon: %v", err)
		}
		defer func() { _ = cli.Close() }()

		if initRes.Daemon.Version != "v0.29.0" || sameState.immediateCalls.Load() != 0 {
			t.Fatalf("expected no restart when candidate CLI matches running daemon, got immediate=%d",
				sameState.immediateCalls.Load())
		}
	})
}

func TestNotifyDaemonUpdatedLifecycle(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	t.Run("not running", func(t *testing.T) {
		sockPath := shortTempSocket(t)
		if got := NotifyDaemonUpdated(context.Background(), sockPath, ""); got != DaemonUpdateNotRunning {
			t.Fatalf("NotifyDaemonUpdated = %q, want %q", got, DaemonUpdateNotRunning)
		}
	})

	t.Run("busy daemon schedules when-idle", func(t *testing.T) {
		sockPath := shortTempSocket(t)
		busy := &fakeDaemonState{version: "v0.29.0", activeTurns: 1}
		startInProcessFakeDaemon(t, sockPath, busy)

		if got := NotifyDaemonUpdated(context.Background(), sockPath, ""); got != DaemonUpdateScheduled {
			t.Fatalf("NotifyDaemonUpdated = %q, want %q", got, DaemonUpdateScheduled)
		}
	})

	t.Run("idle daemon stops and respawns new binary", func(t *testing.T) {
		sockPath := shortTempSocket(t)
		idle := &fakeDaemonState{version: "v0.29.0", activeTurns: 0}
		startInProcessFakeDaemon(t, sockPath, idle)
		newCLI := writeFakeDaemonCLIScript(t, "v0.30.0")

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if got := NotifyDaemonUpdated(ctx, sockPath, newCLI); got != DaemonUpdateRestarted {
			t.Fatalf("NotifyDaemonUpdated = %q, want %q", got, DaemonUpdateRestarted)
		}

		cli, err := Dial(ctx, sockPath)
		if err != nil {
			t.Fatalf("Dial respawned daemon: %v", err)
		}
		defer func() {
			_, _ = cli.DaemonShutdown(context.Background(), false)
			_ = cli.Close()
		}()
		info, err := cli.DaemonInfo(ctx)
		if err != nil {
			t.Fatalf("DaemonInfo: %v", err)
		}
		if info.Version != "v0.30.0" {
			t.Fatalf("respawned daemon version = %q, want v0.30.0", info.Version)
		}
	})
}
