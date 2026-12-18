package remote

import (
	"strings"
	"testing"
)

func TestParseComputeINI(t *testing.T) {
	t.Parallel()

	sample := `
[vm-alpha]
project=example-proj-a
username=alice@example.com
zone=us-central1-c
connection=iap

[vm-beta]
project=example-proj-b
username=bob@corp.example.com
connection=iap

[vm-bare-zone]
project=example-proj-a
username=alice@example.com
us-central1-c
connection=iap

[vm-spaced]  
project=example-proj-a
username=alice@example.com
zone = us-central1-a
connection=iap

# duplicate merges cleanly
[vm-spaced]
default_root = /srv/work

# comment
[vm-missing-project]
username=alice@example.com
zone=us-east1-b
`

	got, err := ParseComputeINI(sample)
	if err != nil {
		t.Fatalf("ParseComputeINI failed: %v", err)
	}
	if len(got.Entries) != 4 {
		t.Fatalf("Entries count = %d, want 4 (%+v)", len(got.Entries), got.Entries)
	}

	if got.Entries[0].ID != "vm-alpha" ||
		!got.Entries[0].Profile.IsGCPIAP() ||
		got.Entries[0].Profile.IAP.Project != "example-proj-a" ||
		got.Entries[0].Profile.IAP.Zone != "us-central1-c" ||
		got.Entries[0].Profile.IAP.Account != "alice@example.com" {
		t.Fatalf("unexpected vm-alpha entry: %+v", got.Entries[0])
	}

	if got.Entries[1].ID != "vm-beta" ||
		got.Entries[1].Profile.IAP.Zone != "" ||
		got.Entries[1].Profile.IAP.Account != "bob@corp.example.com" {
		t.Fatalf("unexpected vm-beta entry: %+v", got.Entries[1])
	}

	// vm-bare-zone still imports (zone="" -> auto-discovery) and emits a warning.
	if got.Entries[2].ID != "vm-bare-zone" || got.Entries[2].Profile.IAP.Zone != "" {
		t.Fatalf("unexpected vm-bare-zone entry: %+v", got.Entries[2])
	}

	// vm-spaced handles trailing section spaces, `zone = ...` whitespace, and merged duplicate.
	if got.Entries[3].ID != "vm-spaced" ||
		got.Entries[3].Profile.IAP.Zone != "us-central1-a" ||
		got.Entries[3].Profile.DefaultRoot != "/srv/work" {
		t.Fatalf("unexpected vm-spaced entry: %+v", got.Entries[3])
	}

	warningsJoined := strings.Join(got.Warnings, "\n")
	if !strings.Contains(warningsJoined, "ignored line without '='") {
		t.Fatalf("expected warning for bare line without '=', got: %q", warningsJoined)
	}
	if !strings.Contains(warningsJoined, "duplicate section [vm-spaced]") {
		t.Fatalf("expected duplicate section warning, got: %q", warningsJoined)
	}
	if !strings.Contains(warningsJoined, "missing required project=") {
		t.Fatalf("expected missing project warning, got: %q", warningsJoined)
	}
}

func TestParseSSHTargetAdHocIAP(t *testing.T) {
	t.Parallel()

	rt, err := ParseSSHTarget("iap://alice@example.com@example-proj-a/us-central1-a/vm-alpha:/srv/app", nil)
	if err != nil {
		t.Fatalf("ParseSSHTarget(iap with zone): %v", err)
	}
	if !rt.Ephemeral || !rt.Profile.IsGCPIAP() ||
		rt.Profile.IAP.Account != "alice@example.com" ||
		rt.Profile.IAP.Project != "example-proj-a" ||
		rt.Profile.IAP.Zone != "us-central1-a" ||
		rt.Profile.IAP.Instance != "vm-alpha" ||
		rt.Workspace.Root != "/srv/app" {
		t.Fatalf("unexpected ad-hoc IAP target: %+v", rt)
	}

	rtAuto, err := ParseSSHTarget("iap://example-proj-a/vm-beta:/srv/repo", nil)
	if err != nil {
		t.Fatalf("ParseSSHTarget(iap auto zone): %v", err)
	}
	if rtAuto.Profile.IAP.Zone != "" || rtAuto.Profile.IAP.Instance != "vm-beta" {
		t.Fatalf("unexpected auto-zone IAP target: %+v", rtAuto)
	}
}

func TestParseComputeINIDefaultRootValidation(t *testing.T) {
	t.Parallel()

	sample := `
[vm-clean]
project=example-proj-a
default_root=/srv//work/../app/

[vm-tilde]
project=example-proj-a
default_root=~/projects//repo/

[vm-bad-rel]
project=example-proj-a
default_root=relative/path

[vm-bad-trav]
project=example-proj-a
default_root=~/../etc
`
	got, err := ParseComputeINI(sample)
	if err != nil {
		t.Fatalf("ParseComputeINI: %v", err)
	}
	if len(got.Entries) != 4 {
		t.Fatalf("Entries count = %d, want 4", len(got.Entries))
	}
	if got.Entries[0].Profile.DefaultRoot != "/srv/app" {
		t.Fatalf("vm-clean DefaultRoot = %q, want /srv/app", got.Entries[0].Profile.DefaultRoot)
	}
	if got.Entries[1].Profile.DefaultRoot != "~/projects/repo" {
		t.Fatalf("vm-tilde DefaultRoot = %q, want ~/projects/repo", got.Entries[1].Profile.DefaultRoot)
	}
	if got.Entries[2].Profile.DefaultRoot != "" {
		t.Fatalf("vm-bad-rel DefaultRoot = %q, want empty", got.Entries[2].Profile.DefaultRoot)
	}
	if got.Entries[3].Profile.DefaultRoot != "" {
		t.Fatalf("vm-bad-trav DefaultRoot = %q, want empty", got.Entries[3].Profile.DefaultRoot)
	}
	joined := strings.Join(got.Warnings, "\n")
	if !strings.Contains(joined, "[vm-bad-rel]: ignored invalid default_root") ||
		!strings.Contains(joined, "[vm-bad-trav]: ignored invalid default_root") {
		t.Fatalf("expected invalid default_root warnings, got: %q", joined)
	}
}

func TestParseComputeINIBareUsernameAndCrossProjectCollision(t *testing.T) {
	t.Parallel()

	sample := `
[web-01]
project=proj-alpha
username=rob
zone=us-central1-a
connection=iap

[web-01]
project=proj-beta
username=alice@example.com
ssh_user=deploy
zone=us-west1-b
connection=iap
`
	got, err := ParseComputeINI(sample)
	if err != nil {
		t.Fatalf("ParseComputeINI: %v", err)
	}
	if len(got.Entries) != 2 {
		t.Fatalf("Entries count = %d, want 2 (%+v)", len(got.Entries), got.Entries)
	}

	e0, e1 := got.Entries[0], got.Entries[1]
	if e0.Profile.IAP.Account != "" || e0.Profile.IAP.SSHUser != "rob" {
		t.Fatalf("bare username routing failed: Account=%q SSHUser=%q, want '' / 'rob'",
			e0.Profile.IAP.Account, e0.Profile.IAP.SSHUser)
	}
	if e1.Profile.IAP.Account != "alice@example.com" || e1.Profile.IAP.SSHUser != "deploy" {
		t.Fatalf("email username + ssh_user failed: Account=%q SSHUser=%q",
			e1.Profile.IAP.Account, e1.Profile.IAP.SSHUser)
	}
	if e0.ID == e1.ID {
		t.Fatalf("colliding [web-01] across different projects were not disambiguated: both got %q", e0.ID)
	}
	want0 := deriveIAPHostID("", "proj-alpha", "web-01")
	want1 := deriveIAPHostID("alice@example.com", "proj-beta", "web-01")
	if e0.ID != want0 || e1.ID != want1 {
		t.Fatalf("disambiguated IDs = (%q, %q), want (%q, %q)", e0.ID, e1.ID, want0, want1)
	}
}
