package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// remoteSessionListTimeout bounds each brain-remote host query so one slow or
// unreachable remote daemon cannot stall the sidebar at startup.
const remoteSessionListTimeout = 4 * time.Second

// sessionLister is the slice of *client.Client the all-hosts session list
// needs. It exists so the merge logic can be tested without a daemon.
type sessionLister interface {
	SessionList(ctx context.Context, root, scope string) (*protocol.SessionListResult, error)
	SessionListFiltered(ctx context.Context, p protocol.SessionListParams) (*protocol.SessionListResult, error)
	RemoteList(ctx context.Context) (*protocol.RemoteListResult, error)
}

// listAllSessions returns local sessions plus those living on brain-remote
// hosts. An unfiltered session/list only walks this machine's project
// registry; brain-remote sessions live in the remote daemon and appear only
// when that host is named explicitly, so without this the GUI sidebar never
// shows them at startup. Remote failures are logged and skipped: a host being
// offline must not hide the local sessions.
func listAllSessions(ctx context.Context, cli sessionLister) (*protocol.SessionListResult, error) {
	base, err := cli.SessionListFiltered(ctx, protocol.SessionListParams{IncludeArchived: true})
	if err != nil {
		return nil, fmt.Errorf("list local sessions: %w", err)
	}
	remotes, err := cli.RemoteList(ctx)
	if err != nil {
		slog.Warn("desktop: list remote hosts for session list failed", "error", err)
		return base, nil
	}
	var hosts []string
	for _, h := range remotes.Hosts {
		if h.BrainRemoteEnabled && h.BrainRemoteConsented {
			hosts = append(hosts, h.ID)
		}
	}
	if len(hosts) == 0 {
		return base, nil
	}

	results := make([][]protocol.SessionSummary, len(hosts))
	var wg sync.WaitGroup
	for i, hostID := range hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hctx, cancel := context.WithTimeout(ctx, remoteSessionListTimeout)
			defer cancel()
			res, lErr := cli.SessionListFiltered(hctx, protocol.SessionListParams{HostID: hostID, IncludeArchived: true})
			if lErr != nil {
				slog.Warn("desktop: list brain-remote sessions failed", "host", hostID, "error", lErr)
				return
			}
			results[i] = res.Sessions
		}()
	}
	wg.Wait()

	seen := make(map[string]bool, len(base.Sessions))
	for _, s := range base.Sessions {
		seen[s.SessionID] = true
	}
	merged := base.Sessions
	for _, list := range results {
		for _, s := range list {
			if seen[s.SessionID] {
				continue
			}
			seen[s.SessionID] = true
			merged = append(merged, s)
		}
	}
	return &protocol.SessionListResult{Sessions: merged}, nil
}
