package remote

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/storage"
)

func TestParseAdHocIAPTargetAccountAndProjectIsolation(t *testing.T) {
	t.Parallel()

	aliceProjA, err := ParseSSHTarget("iap://alice@example.com@proj-a/us-central1-a/vm-1:/srv/app", nil)
	if err != nil {
		t.Fatalf("alice proj-a: %v", err)
	}
	bobProjA, err := ParseSSHTarget("iap://bob@example.com@proj-a/us-central1-a/vm-1:/srv/app", nil)
	if err != nil {
		t.Fatalf("bob proj-a: %v", err)
	}
	aliceProjB, err := ParseSSHTarget("iap://alice@example.com@proj-b/us-central1-a/vm-1:/srv/app", nil)
	if err != nil {
		t.Fatalf("alice proj-b: %v", err)
	}
	noAcctProjA, err := ParseSSHTarget("iap://proj-a/us-central1-a/vm-1:/srv/app", nil)
	if err != nil {
		t.Fatalf("no-account proj-a: %v", err)
	}

	if aliceProjA.Workspace.HostID == bobProjA.Workspace.HostID {
		t.Fatalf("alice and bob collapsed onto same HostID %q", aliceProjA.Workspace.HostID)
	}
	if aliceProjA.Workspace.HostID == aliceProjB.Workspace.HostID {
		t.Fatalf("proj-a and proj-b collapsed onto same HostID %q", aliceProjA.Workspace.HostID)
	}
	if aliceProjA.Workspace.HostID == noAcctProjA.Workspace.HostID {
		t.Fatalf("account and accountless targets collapsed onto same HostID %q", aliceProjA.Workspace.HostID)
	}

	if got, want := aliceProjA.Profile.TargetSummary(), "iap://alice@example.com@proj-a/us-central1-a/vm-1"; got != want {
		t.Fatalf("alice TargetSummary = %q, want %q", got, want)
	}
	if got, want := bobProjA.Profile.TargetSummary(), "iap://bob@example.com@proj-a/us-central1-a/vm-1"; got != want {
		t.Fatalf("bob TargetSummary = %q, want %q", got, want)
	}
	if got, want := noAcctProjA.Profile.TargetSummary(), "iap://proj-a/us-central1-a/vm-1"; got != want {
		t.Fatalf("no-account TargetSummary = %q, want %q", got, want)
	}

	// Long account + project names must remain <= 64 chars, valid, and distinct across instances.
	long1, err := ParseSSHTarget("iap://very.long.engineer.name@corp-subsidiary.example.com@my-long-production-gcp-project/us-central1-a/gpu-worker-01:/srv", nil)
	if err != nil {
		t.Fatalf("long1: %v", err)
	}
	long2, err := ParseSSHTarget("iap://very.long.engineer.name@corp-subsidiary.example.com@my-long-production-gcp-project/us-central1-a/gpu-worker-02:/srv", nil)
	if err != nil {
		t.Fatalf("long2: %v", err)
	}
	for _, id := range []string{long1.Workspace.HostID, long2.Workspace.HostID} {
		if len(id) > 64 {
			t.Fatalf("HostID %q exceeds 64 chars (%d)", id, len(id))
		}
		if err := storage.ValidateHostID(id); err != nil {
			t.Fatalf("ValidateHostID(%q): %v", id, err)
		}
	}
	if long1.Workspace.HostID == long2.Workspace.HostID {
		t.Fatalf("long ad-hoc IAP targets collided on HostID %q", long1.Workspace.HostID)
	}
}
