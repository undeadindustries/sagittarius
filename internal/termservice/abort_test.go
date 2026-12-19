package termservice_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/undeadindustries/sagittarius/internal/termservice"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

func newLinuxFakeHost() *fakeHost {
	return &fakeHost{
		info:   tools.HostInfo{OS: "linux", Shell: "/bin/sh"},
		statOK: map[string]bool{"/bin/sh": false},
	}
}

// TestDetachDiscardsQueuedOutput verifies that removing a subscriber (Detach,
// DetachConn, or replacement Attach with the same subID) drops its pending
// queue and waits for its pump, so a stale subscriber never delivers output
// after the call returns.
func TestDetachDiscardsQueuedOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		remove func(mgr *termservice.Manager, root, termID string) error
	}{
		{
			name: "Detach",
			remove: func(mgr *termservice.Manager, root, termID string) error {
				return mgr.Detach(root, termID, "slow")
			},
		},
		{
			name: "DetachConn",
			remove: func(mgr *termservice.Manager, _, _ string) error {
				mgr.DetachConn("conn-slow")
				return nil
			},
		},
		{
			name: "replacement Attach",
			remove: func(mgr *termservice.Manager, root, termID string) error {
				_, err := mgr.Attach(root, termID, "conn-slow", "slow", 0, 0, nil, nil)
				return err
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				host := newLinuxFakeHost()
				mgr := termservice.NewManager(termservice.ManagerOptions{})
				t.Cleanup(func() { _ = mgr.Close() })

				info, err := mgr.Create(t.Context(), termservice.CreateSpec{
					WorkspaceKey: root,
					Root:         root,
					Host:         host,
					OwnerConnID:  "conn-observer",
				})
				if err != nil {
					t.Fatalf("Create: %v", err)
				}
				pty := host.ptys[0]

				gate := make(chan struct{})
				var closeGateOnce sync.Once
				closeGate := func() { closeGateOnce.Do(func() { close(gate) }) }
				t.Cleanup(closeGate)

				var slowCalls atomic.Int32
				if _, err := mgr.Attach(root, info.ID, "conn-slow", "slow", 0, 0, func(string, []byte) {
					if slowCalls.Add(1) == 1 {
						<-gate
					}
				}, nil); err != nil {
					t.Fatalf("Attach slow: %v", err)
				}

				var obsMu sync.Mutex
				obsChunks := 0
				obsDone := make(chan struct{})
				if _, err := mgr.Attach(root, info.ID, "conn-observer", "observer", 0, 0, func(string, []byte) {
					obsMu.Lock()
					defer obsMu.Unlock()
					obsChunks++
					if obsChunks == 3 {
						close(obsDone)
					}
				}, nil); err != nil {
					t.Fatalf("Attach observer: %v", err)
				}

				// Emit one at a time and wait for the bubble to settle so the slow
				// pump blocks on chunk one while chunks two and three sit queued.
				for _, chunk := range []string{"one", "two", "three"} {
					pty.emit([]byte(chunk))
					synctest.Wait()
				}
				select {
				case <-obsDone:
				default:
					t.Fatal("observer did not receive all chunks")
				}

				removed := make(chan error, 1)
				go func() { removed <- tc.remove(mgr, root, info.ID) }()
				synctest.Wait()

				select {
				case err := <-removed:
					t.Fatalf("remove returned before the blocked pump exited (err=%v)", err)
				default:
				}
				closeGate()
				synctest.Wait()
				select {
				case err := <-removed:
					if err != nil {
						t.Fatalf("remove: %v", err)
					}
				default:
					t.Fatal("remove did not return after pump unblocked")
				}

				if got := slowCalls.Load(); got != 1 {
					t.Fatalf("slow subscriber onOut calls = %d, want 1 (queued output must be discarded)", got)
				}
			})
		})
	}
}

// TestKillHost verifies KillHost terminates only terminals bound to the given
// remote host and ignores the empty (local) host ID.
func TestKillHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		killHostID string
		wantKilled []bool // indexed like hostIDs below
	}{
		{name: "kills only matching host", killHostID: "h1", wantKilled: []bool{true, true, false, false}},
		{name: "empty host id is a no-op", killHostID: "", wantKilled: []bool{false, false, false, false}},
		{name: "unknown host is a no-op", killHostID: "nope", wantKilled: []bool{false, false, false, false}},
	}
	hostIDs := []string{"h1", "h1", "h2", ""}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				host := newLinuxFakeHost()
				mgr := termservice.NewManager(termservice.ManagerOptions{})
				t.Cleanup(func() { _ = mgr.Close() })

				ids := make([]string, len(hostIDs))
				for i, hid := range hostIDs {
					info, err := mgr.Create(t.Context(), termservice.CreateSpec{
						WorkspaceKey: root + "|" + hid,
						HostID:       hid,
						Root:         root,
						Host:         host,
					})
					if err != nil {
						t.Fatalf("Create %d: %v", i, err)
					}
					ids[i] = info.ID
				}

				mgr.KillHost(tc.killHostID)

				for i, want := range tc.wantKilled {
					if got := host.ptys[i].killed.Load(); got != want {
						t.Fatalf("terminal %d (host %q) killed = %v, want %v", i, hostIDs[i], got, want)
					}
					listed := false
					for _, inf := range mgr.List(root + "|" + hostIDs[i]) {
						if inf.ID == ids[i] {
							listed = true
						}
					}
					if listed == want {
						t.Fatalf("terminal %d listed = %v after KillHost, want %v", i, listed, !want)
					}
				}
			})
		})
	}
}
