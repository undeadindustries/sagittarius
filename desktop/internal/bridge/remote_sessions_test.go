package bridge

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

type fakeLister struct {
	local   []protocol.SessionSummary
	hosts   []protocol.RemoteHostItem
	remote  map[string][]protocol.SessionSummary
	failFor map[string]bool

	mu      sync.Mutex
	queried []string
}

func (f *fakeLister) SessionList(context.Context, string, string) (*protocol.SessionListResult, error) {
	return &protocol.SessionListResult{Sessions: f.local}, nil
}

func (f *fakeLister) SessionListFiltered(_ context.Context, p protocol.SessionListParams) (*protocol.SessionListResult, error) {
	if p.HostID == "" {
		return &protocol.SessionListResult{Sessions: f.local}, nil
	}
	f.mu.Lock()
	f.queried = append(f.queried, p.HostID)
	f.mu.Unlock()
	if f.failFor[p.HostID] {
		return nil, errors.New("host offline")
	}
	return &protocol.SessionListResult{Sessions: f.remote[p.HostID]}, nil
}

func (f *fakeLister) RemoteList(context.Context) (*protocol.RemoteListResult, error) {
	return &protocol.RemoteListResult{Hosts: f.hosts}, nil
}

// TestListAllSessionsMergesBrainRemoteHosts: consented brain-remote hosts are
// queried and merged (deduplicated), non-brain hosts are not queried, and an
// offline host is skipped without hiding everything else.
func TestListAllSessionsMergesBrainRemoteHosts(t *testing.T) {
	f := &fakeLister{
		local: []protocol.SessionSummary{{SessionID: "local-1"}},
		hosts: []protocol.RemoteHostItem{
			{ID: "brain", BrainRemoteEnabled: true, BrainRemoteConsented: true},
			{ID: "unconsented", BrainRemoteEnabled: true},
			{ID: "plain"},
			{ID: "offline", BrainRemoteEnabled: true, BrainRemoteConsented: true},
		},
		remote: map[string][]protocol.SessionSummary{
			"brain": {{SessionID: "remote-1", HostID: "brain"}, {SessionID: "local-1"}},
		},
		failFor: map[string]bool{"offline": true},
	}

	got, err := listAllSessions(context.Background(), f)
	if err != nil {
		t.Fatalf("listAllSessions: %v", err)
	}
	ids := make(map[string]int)
	for _, s := range got.Sessions {
		ids[s.SessionID]++
	}
	if len(got.Sessions) != 2 || ids["local-1"] != 1 || ids["remote-1"] != 1 {
		t.Fatalf("sessions = %+v, want local-1 and remote-1 once each", got.Sessions)
	}
	queried := make(map[string]bool)
	for _, h := range f.queried {
		queried[h] = true
	}
	if !queried["brain"] || !queried["offline"] || queried["plain"] || queried["unconsented"] {
		t.Fatalf("queried hosts = %v, want only consented brain-remote hosts", f.queried)
	}
}
