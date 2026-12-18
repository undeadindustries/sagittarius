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

func TestParseSSHTargetBracketedIPv6(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		spec     string
		wantSSH  string
		wantRoot string
		wantErr  bool
	}{
		{
			name:     "user and bracketed IPv6",
			spec:     "user@[2001:db8::1]:/srv/app",
			wantSSH:  "user@2001:db8::1",
			wantRoot: "/srv/app",
		},
		{
			name:     "loopback bracketed IPv6",
			spec:     "[::1]:/srv/app",
			wantSSH:  "::1",
			wantRoot: "/srv/app",
		},
		{
			name:     "zone-id bracketed IPv6",
			spec:     "ops@[fe80::1%eth0]:/var/www",
			wantSSH:  "ops@fe80::1%eth0",
			wantRoot: "/var/www",
		},
		{
			name:    "missing closing bracket",
			spec:    "user@[2001:db8::1:/srv/app",
			wantErr: true,
		},
		{
			name:    "empty bracketed host",
			spec:    "[]:/srv/app",
			wantErr: true,
		},
		{
			name:    "missing colon after closing bracket",
			spec:    "[::1]/srv/app",
			wantErr: true,
		},
		{
			name:    "missing remote path after colon",
			spec:    "[::1]:",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rt, err := ParseSSHTarget(tc.spec, nil)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseSSHTarget(%q) succeeded (%+v), want error", tc.spec, rt)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseSSHTarget(%q): %v", tc.spec, err)
			}
			if rt.Profile.SSH != tc.wantSSH {
				t.Fatalf("Profile.SSH = %q, want %q", rt.Profile.SSH, tc.wantSSH)
			}
			if rt.Workspace.Root != tc.wantRoot {
				t.Fatalf("Workspace.Root = %q, want %q", rt.Workspace.Root, tc.wantRoot)
			}
			if err := storage.ValidateHostID(rt.Workspace.HostID); err != nil {
				t.Fatalf("ValidateHostID(%q): %v", rt.Workspace.HostID, err)
			}
		})
	}
}
