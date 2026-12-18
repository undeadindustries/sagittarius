package remote

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func testPublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return pk
}

func TestGCEResolverZoneDiscoveryAndOSLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)

	var (
		mu             sync.Mutex
		importedKeyReq map[string]any
		importedParent string
	)

	computeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/projects/example-proj-123/aggregated/instances":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": map[string]any{
					"zones/us-central1-c": map[string]any{
						"instances": []map[string]any{
							{
								"id":   "42424242",
								"name": "worker-vm-01",
								"zone": "https://www.googleapis.com/compute/v1/projects/example-proj-123/zones/us-central1-c",
								"networkInterfaces": []map[string]any{
									{"name": "nic0"},
								},
								"metadata": map[string]any{
									"items": []map[string]any{
										{"key": "enable-oslogin", "value": "TRUE"},
										{"key": "enable-guest-attributes", "value": "true"},
									},
								},
							},
						},
					},
				},
			})
		case "/projects/example-proj-123":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "example-proj-123",
			})
		case "/projects/example-proj-123/zones/us-central1-c/instances/worker-vm-01/getGuestAttributes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"queryValue": map[string]any{
					"items": []map[string]any{},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer computeSrv.Close()

	oslSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		importedParent = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&importedKeyReq)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"loginProfile": map[string]any{
				"name": "alice@example.com",
				"posixAccounts": []map[string]any{
					{"username": "alice_example_com", "primary": true},
				},
			},
		})
	}))
	defer oslSrv.Close()

	tp := NewGCPTokenProvider()
	tp.storeCache(gcpTokenCacheKey(&config.GCPIAPConfig{Account: "alice@example.com"}), cachedGCPToken{
		token: "test-token",
		email: "alice@example.com",
	})

	resolver := NewGCEResolver(tp)
	resolver.computeEndpoint = computeSrv.URL + "/"
	resolver.osloginEndpoint = oslSrv.URL + "/"

	res, err := resolver.Resolve(context.Background(), &config.GCPIAPConfig{
		Project:  "example-proj-123",
		Instance: "worker-vm-01",
		Account:  "alice@example.com",
	})
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if res.Zone != "us-central1-c" {
		t.Fatalf("Zone = %q, want us-central1-c", res.Zone)
	}
	if !res.OSLoginEnabled || res.SSHUser != "alice_example_com" {
		t.Fatalf("OSLogin = %v user=%q, want true / alice_example_com", res.OSLoginEnabled, res.SSHUser)
	}
	if len(res.Signers) == 0 {
		t.Fatal("expected generated ed25519 signer")
	}
	if !strings.Contains(importedParent, "users/alice@example.com") {
		t.Fatalf("OS Login import path = %q", importedParent)
	}
	mu.Lock()
	hasExp := importedKeyReq["expirationTimeUsec"] != nil
	mu.Unlock()
	if !hasExp {
		t.Fatal("expected expirationTimeUsec on OS Login importSshPublicKey")
	}
}

func TestGCEResolverMetadataPushAndHostKeyVerification(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)

	var (
		mu             sync.Mutex
		pushedMetadata map[string]any
	)

	computeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/projects/example-proj-123/zones/us-west1-a/instances/legacy-vm":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":   "777888999",
				"name": "legacy-vm",
				"zone": "https://www.googleapis.com/compute/v1/projects/example-proj-123/zones/us-west1-a",
				"metadata": map[string]any{
					"fingerprint": "fp-1",
					"items": []map[string]any{
						{"key": "ssh-keys", "value": "existing:ssh-ed25519 AAAAold existing"},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/projects/example-proj-123":
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "example-proj-123"})
		case r.Method == http.MethodPost && r.URL.Path == "/projects/example-proj-123/zones/us-west1-a/instances/legacy-vm/setMetadata":
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&pushedMetadata)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "op-1"})
		case r.Method == http.MethodPost && r.URL.Path == "/projects/example-proj-123/zones/us-west1-a/operations/op-1/wait":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "DONE"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer computeSrv.Close()

	tp := NewGCPTokenProvider()
	tp.storeCache(gcpTokenCacheKey(&config.GCPIAPConfig{Account: "bob@example.com"}), cachedGCPToken{
		token: "tok",
		email: "bob@example.com",
	})
	resolver := NewGCEResolver(tp)
	resolver.computeEndpoint = computeSrv.URL + "/"

	cfg := &config.GCPIAPConfig{
		Project:  "example-proj-123",
		Zone:     "us-west1-a",
		Instance: "legacy-vm",
		Account:  "bob@example.com",
		SSHUser:  "bob",
	}
	res, err := resolver.Resolve(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if res.OSLoginEnabled || res.SSHUser != "bob" {
		t.Fatalf("unexpected resolved posture: %+v", res)
	}

	if err := resolver.PushExpiringInstanceSSHKey(context.Background(), cfg, res); err != nil {
		t.Fatalf("PushExpiringInstanceSSHKey failed: %v", err)
	}
	mu.Lock()
	rawItems, _ := pushedMetadata["items"].([]any)
	mu.Unlock()
	if len(rawItems) == 0 {
		t.Fatal("expected metadata items in setMetadata")
	}
	firstItem := rawItems[0].(map[string]any)
	valStr, _ := firstItem["value"].(string)
	if !strings.Contains(valStr, "existing:ssh-ed25519") || !strings.Contains(valStr, "bob:ssh-ed25519") || !strings.Contains(valStr, "google-ssh") {
		t.Fatalf("ssh-keys value missing existing or google-ssh entry: %q", valStr)
	}

	// Host key callback tests:
	// 1. Guest attributes takes precedence and rejects mismatch.
	goodKey := testPublicKey(t)
	badKey := testPublicKey(t)
	resWithGuest := *res
	resWithGuest.GuestHostKeys = []ssh.PublicKey{goodKey}
	cbGuest := resolver.HostKeyCallback(&resWithGuest, 22)
	addr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22}
	if err := cbGuest("compute.777888999:22", addr, goodKey); err != nil {
		t.Fatalf("guest key verify failed: %v", err)
	}
	if err := cbGuest("compute.777888999:22", addr, badKey); err == nil {
		t.Fatal("expected mismatch against guest attributes key")
	}

	// 2. TOFU persistence in ~/.sagittarius/ssh/gcp_known_hosts accepts first key and rejects key swap.
	cbTOFU := resolver.HostKeyCallback(res, 22)
	if err := cbTOFU("compute.777888999:22", addr, goodKey); err != nil {
		t.Fatalf("initial TOFU failed: %v", err)
	}
	if err := cbTOFU("compute.777888999:22", addr, goodKey); err != nil {
		t.Fatalf("repeat TOFU failed: %v", err)
	}
	if err := cbTOFU("compute.777888999:22", addr, badKey); err == nil {
		t.Fatal("expected hard failure on changed host key for same compute.<id>")
	}

	// 3. Existing ~/.ssh/google_compute_known_hosts is honored read-only.
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	otherKey := testPublicKey(t)
	gceRes := *res
	gceRes.InstanceID = "555666777"
	line := knownhosts.Line([]string{"compute.555666777"}, otherKey)
	if err := os.WriteFile(filepath.Join(home, ".ssh", "google_compute_known_hosts"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cbGCE := resolver.HostKeyCallback(&gceRes, 22)
	if err := cbGCE("compute.555666777:22", addr, otherKey); err != nil {
		t.Fatalf("google_compute_known_hosts verification failed: %v", err)
	}
	if err := cbGCE("compute.555666777:22", addr, badKey); err == nil {
		t.Fatal("expected mismatch against google_compute_known_hosts")
	}
}

func TestGCEHostKeyCallbackTOFUWithIAPAddr(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)

	resolver := NewGCEResolver(NewGCPTokenProvider())
	res := &resolvedGCEInstance{
		Project:    "example-proj-123",
		Zone:       "us-central1-a",
		Instance:   "worker-vm-01",
		InstanceID: "1234567890",
	}

	goodKey := testPublicKey(t)
	badKey := testPublicKey(t)

	// Exercise both the new single-colon IAP RemoteAddr and a legacy multi-colon
	// label to ensure HostKeyCallback always normalizes to compute.<id>:22.
	addrs := []net.Addr{
		iapAddr{label: net.JoinHostPort("worker-vm-01.us-central1-a.example-proj-123.iap", "22")},
		iapAddr{label: "iap://example-proj-123/us-central1-a/worker-vm-01:22"},
	}

	cb := resolver.HostKeyCallback(res, 22)
	// First-run TOFU persists into ~/.sagittarius/ssh/gcp_known_hosts.
	if err := cb("compute.1234567890:22", addrs[0], goodKey); err != nil {
		t.Fatalf("first-run TOFU with IAP addr failed: %v", err)
	}

	// Second connection against the same gcp_known_hosts succeeds (even with a
	// fresh GCEResolver and multi-colon remote addr).
	resolver2 := NewGCEResolver(NewGCPTokenProvider())
	cb2 := resolver2.HostKeyCallback(res, 22)
	for _, a := range addrs {
		if err := cb2("compute.1234567890:22", a, goodKey); err != nil {
			t.Fatalf("second connection verification with remote %q failed: %v", a.String(), err)
		}
	}

	// Mismatched host key must be rejected.
	if err := cb2("compute.1234567890:22", addrs[0], badKey); err == nil {
		t.Fatal("expected mismatched host key to be rejected")
	}
}

func TestGCEResolverCacheKeyIsolation(t *testing.T) {
	t.Parallel()

	base := &config.GCPIAPConfig{
		Project:  "proj-1",
		Zone:     "us-central1-a",
		Instance: "vm-1",
		Account:  "alice@example.com",
		SSHUser:  "alice",
	}
	baseWithDefaultNIC := &config.GCPIAPConfig{
		Project:  "proj-1",
		Zone:     "us-central1-a",
		Instance: "vm-1",
		Account:  "ALICE@example.com",
		SSHUser:  "alice",
		NIC:      "nic0",
	}
	if gceResolverCacheKey(base) != gceResolverCacheKey(baseWithDefaultNIC) {
		t.Fatalf("empty NIC and nic0 (or account case) should share cache key: %q vs %q",
			gceResolverCacheKey(base), gceResolverCacheKey(baseWithDefaultNIC))
	}

	diffNIC := *base
	diffNIC.NIC = "nic1"
	if gceResolverCacheKey(base) == gceResolverCacheKey(&diffNIC) {
		t.Fatal("distinct NICs collided in gceResolverCacheKey")
	}

	diffCreds := *base
	diffCreds.CredentialsFile = "/tmp/sa-a.json"
	diffCredsB := *base
	diffCredsB.CredentialsFile = "/tmp/sa-b.json"
	if gceResolverCacheKey(base) == gceResolverCacheKey(&diffCreds) || gceResolverCacheKey(&diffCreds) == gceResolverCacheKey(&diffCredsB) {
		t.Fatal("distinct CredentialsFile values collided in gceResolverCacheKey")
	}

	uncleanCreds := *base
	uncleanCreds.CredentialsFile = "/tmp/sub/../sa-a.json"
	if gceResolverCacheKey(&diffCreds) != gceResolverCacheKey(&uncleanCreds) {
		t.Fatal("equivalent CredentialsFile paths should normalize to the same cache key")
	}
}

func TestEnsureGCPSshKeyPairConcurrent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)

	const workers = 16
	start := make(chan struct{})
	type result struct {
		privPath string
		pubLine  string
		pubBytes []byte
		err      error
	}
	results := make([]result, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			<-start
			p, s, pub, err := ensureGCPSshKeyPair()
			var pubBytes []byte
			if s != nil {
				pubBytes = s.PublicKey().Marshal()
			}
			results[i] = result{privPath: p, pubLine: pub, pubBytes: pubBytes, err: err}
		})
	}
	close(start)
	wg.Wait()

	for i, r := range results {
		if r.err != nil {
			t.Fatalf("worker %d failed: %v", i, r.err)
		}
		if r.privPath != results[0].privPath || r.pubLine != results[0].pubLine || string(r.pubBytes) != string(results[0].pubBytes) {
			t.Fatalf("worker %d returned divergent keypair from worker 0", i)
		}
	}

	if runtime.GOOS != "windows" {
		st, err := os.Stat(results[0].privPath)
		if err != nil {
			t.Fatalf("stat private key: %v", err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("private key mode = %o, want 0600", st.Mode().Perm())
		}
	}
}

func TestPruneAndAppendSSHKeys(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	existing := strings.Join([]string{
		"existing:ssh-ed25519 AAAApermanent existing@host",
		`alice:ssh-ed25519 AAAAexpired google-ssh {"userName":"alice@example.com","expireOn":"2026-06-14T12:00:00+0000"}`,
		`carol:ssh-ed25519 AAAAvalid google-ssh {"userName":"carol@example.com","expireOn":"2026-06-16T12:00:00+0000"}`,
		`bob:ssh-ed25519 AAAAbobkey google-ssh {"userName":"bob@example.com","expireOn":"2026-06-16T12:00:00+0000"}`,
		`dave:ssh-ed25519 AAAAexpRFC3339 google-ssh {"userName":"dave@example.com","expireOn":"2026-06-01T00:00:00Z"}`,
	}, "\n")

	newEntry := `bob:ssh-ed25519 AAAAbobkey google-ssh {"userName":"bob@example.com","expireOn":"2026-06-16T12:00:00+0000"}`
	got := pruneAndAppendSSHKeys(existing, "bob", "ssh-ed25519", "AAAAbobkey", newEntry, now)

	lines := strings.Split(got, "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines after pruning expired & duplicate entries, got %d:\n%s", len(lines), got)
	}
	if lines[0] != "existing:ssh-ed25519 AAAApermanent existing@host" {
		t.Fatalf("permanent key not preserved: %q", lines[0])
	}
	if !strings.Contains(lines[1], "carol:ssh-ed25519 AAAAvalid") {
		t.Fatalf("non-expired other-user google-ssh key not preserved: %q", lines[1])
	}
	if lines[2] != newEntry {
		t.Fatalf("new entry not appended: %q", lines[2])
	}
}

func TestGCEHostKeyCallbackFailsClosedOnUnreadableOrMalformedKnownHosts(t *testing.T) {
	addr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22}
	attackerKey := testPublicKey(t)

	t.Run("empty known_hosts still allows initial TOFU", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sshDir, "google_compute_known_hosts"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		khPath, err := sagittariusGCPKnownHostsPath()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(khPath, []byte("# comment only\n\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		resolver := NewGCEResolver(NewGCPTokenProvider())
		cb := resolver.HostKeyCallback(&resolvedGCEInstance{
			Project:    "example-proj-123",
			Zone:       "us-central1-a",
			Instance:   "vm-empty",
			InstanceID: "111222333",
		}, 22)
		if err := cb("compute.111222333:22", addr, attackerKey); err != nil {
			t.Fatalf("expected empty/comment-only known_hosts to allow TOFU, got: %v", err)
		}
	})

	t.Run("malformed google_compute_known_hosts fails closed", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		gceKH := filepath.Join(sshDir, "google_compute_known_hosts")
		if err := os.WriteFile(gceKH, []byte("compute.444555666 invalid-key-type !!!not-base64!!!\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		resolver := NewGCEResolver(NewGCPTokenProvider())
		cb := resolver.HostKeyCallback(&resolvedGCEInstance{
			Project:    "example-proj-123",
			Zone:       "us-central1-a",
			Instance:   "vm-malformed-gce",
			InstanceID: "444555666",
		}, 22)
		if err := cb("compute.444555666:22", addr, attackerKey); err == nil {
			t.Fatal("expected malformed google_compute_known_hosts to fail closed instead of falling through to TOFU")
		}
	})

	t.Run("malformed sagittarius gcp_known_hosts fails closed", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		khPath, err := sagittariusGCPKnownHostsPath()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(khPath, []byte("corrupted line without key\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		resolver := NewGCEResolver(NewGCPTokenProvider())
		cb := resolver.HostKeyCallback(&resolvedGCEInstance{
			Project:    "example-proj-123",
			Zone:       "us-central1-a",
			Instance:   "vm-malformed-sag",
			InstanceID: "777888999",
		}, 22)
		if err := cb("compute.777888999:22", addr, attackerKey); err == nil {
			t.Fatal("expected malformed gcp_known_hosts to fail closed")
		}
	})

	t.Run("unreadable known_hosts files fail closed", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("POSIX chmod 0000 permission enforcement requires non-root Unix")
		}
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		pinnedKey := testPublicKey(t)
		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		gceKH := filepath.Join(sshDir, "google_compute_known_hosts")
		line := knownhosts.Line([]string{"compute.999888777"}, pinnedKey)
		if err := os.WriteFile(gceKH, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(gceKH, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(gceKH, 0o600) })

		resolver := NewGCEResolver(NewGCPTokenProvider())
		cb := resolver.HostKeyCallback(&resolvedGCEInstance{
			Project:    "example-proj-123",
			Zone:       "us-central1-a",
			Instance:   "vm-unreadable-gce",
			InstanceID: "999888777",
		}, 22)
		if err := cb("compute.999888777:22", addr, attackerKey); err == nil {
			t.Fatal("expected unreadable google_compute_known_hosts to fail closed instead of TOFU-accepting attacker key")
		}

		// Restore google_compute_known_hosts removal and test unreadable gcp_known_hosts.
		if err := os.Chmod(gceKH, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(gceKH); err != nil {
			t.Fatal(err)
		}

		khPath, err := sagittariusGCPKnownHostsPath()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(khPath, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(khPath, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(khPath, 0o600) })

		if err := cb("compute.999888777:22", addr, attackerKey); err == nil {
			t.Fatal("expected unreadable gcp_known_hosts to fail closed")
		}
	})
}

func TestDefaultGCPProject(t *testing.T) {
	clearEnv := func(t *testing.T) {
		t.Helper()
		t.Setenv("GOOGLE_CLOUD_PROJECT", "")
		t.Setenv("GCLOUD_PROJECT", "")
		t.Setenv("CLOUDSDK_CORE_PROJECT", "")
		t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "")
		t.Setenv("CLOUDSDK_CONFIG", "")
		t.Setenv("HOME", t.TempDir())
		if runtime.GOOS == "windows" {
			t.Setenv("APPDATA", t.TempDir())
		}
	}

	t.Run("empty when nothing configured", func(t *testing.T) {
		clearEnv(t)
		if got := DefaultGCPProject(); got != "" {
			t.Fatalf("DefaultGCPProject() = %q, want empty", got)
		}
	})

	t.Run("env precedence", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("CLOUDSDK_CORE_PROJECT", "core-proj")
		if got := DefaultGCPProject(); got != "core-proj" {
			t.Fatalf("CLOUDSDK_CORE_PROJECT = %q, want core-proj", got)
		}
		t.Setenv("GCLOUD_PROJECT", "gcloud-proj")
		if got := DefaultGCPProject(); got != "gcloud-proj" {
			t.Fatalf("GCLOUD_PROJECT = %q, want gcloud-proj", got)
		}
		t.Setenv("GOOGLE_CLOUD_PROJECT", "google-proj")
		if got := DefaultGCPProject(); got != "google-proj" {
			t.Fatalf("GOOGLE_CLOUD_PROJECT = %q, want google-proj", got)
		}
	})

	t.Run("standard gcloud config_default and active_config", func(t *testing.T) {
		clearEnv(t)
		gcloudDir := filepath.Join(t.TempDir(), "gcloud")
		cfgDir := filepath.Join(gcloudDir, "configurations")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CLOUDSDK_CONFIG", gcloudDir)

		defaultINI := "# comment\n[compute]\nzone = us-central1-a\n\n[core]\naccount = alice@example.com\nproject = default-proj\n"
		if err := os.WriteFile(filepath.Join(cfgDir, "config_default"), []byte(defaultINI), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := DefaultGCPProject(); got != "default-proj" {
			t.Fatalf("config_default = %q, want default-proj", got)
		}

		// active_config file switches configuration.
		workINI := "[core]\nproject = work-proj\n"
		if err := os.WriteFile(filepath.Join(cfgDir, "config_work"), []byte(workINI), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gcloudDir, "active_config"), []byte("work\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := DefaultGCPProject(); got != "work-proj" {
			t.Fatalf("active_config work = %q, want work-proj", got)
		}

		// CLOUDSDK_ACTIVE_CONFIG_NAME overrides active_config file.
		stagingINI := "[core]\nproject = staging-proj\n"
		if err := os.WriteFile(filepath.Join(cfgDir, "config_staging"), []byte(stagingINI), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "staging")
		if got := DefaultGCPProject(); got != "staging-proj" {
			t.Fatalf("CLOUDSDK_ACTIVE_CONFIG_NAME = %q, want staging-proj", got)
		}

		// Traversal in active config name must be rejected cleanly.
		t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "../evil")
		if got := DefaultGCPProject(); got != "" {
			t.Fatalf("unsafe active config = %q, want empty", got)
		}
	})
}

func TestGCEResolverListInstances(t *testing.T) {
	var (
		mu    sync.Mutex
		pages int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/projects/demo-proj/aggregated/instances" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		pages++
		mu.Unlock()
		switch r.URL.Query().Get("pageToken") {
		case "":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nextPageToken": "page-2",
				"items": map[string]any{
					"zones/us-west1-b": map[string]any{
						"instances": []map[string]any{
							{
								"name":        "z-stopped",
								"zone":        "https://www.googleapis.com/compute/v1/projects/demo-proj/zones/us-west1-b",
								"status":      "TERMINATED",
								"machineType": "https://www.googleapis.com/compute/v1/projects/demo-proj/zones/us-west1-b/machineTypes/e2-medium",
								"networkInterfaces": []map[string]any{
									{"networkIP": "10.0.0.2"},
								},
							},
							{
								"name":        "beta-vm",
								"zone":        "https://www.googleapis.com/compute/v1/projects/demo-proj/zones/us-west1-b",
								"status":      "RUNNING",
								"machineType": "https://www.googleapis.com/compute/v1/projects/demo-proj/zones/us-west1-b/machineTypes/n2-standard-4",
								"networkInterfaces": []map[string]any{
									{
										"networkIP":     "10.0.0.3",
										"accessConfigs": []map[string]any{{"natIP": "34.1.2.3"}},
									},
								},
							},
						},
					},
				},
			})
		case "page-2":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": map[string]any{
					"zones/us-central1-a": map[string]any{
						"instances": []map[string]any{
							{
								"name":        "alpha-vm",
								"zone":        "https://www.googleapis.com/compute/v1/projects/demo-proj/zones/us-central1-a",
								"status":      "RUNNING",
								"machineType": "https://www.googleapis.com/compute/v1/projects/demo-proj/zones/us-central1-a/machineTypes/g2-standard-8",
								"networkInterfaces": []map[string]any{
									{"networkIP": "10.1.0.5"},
								},
							},
							{
								"name":        "alpha-vm",
								"zone":        "https://www.googleapis.com/compute/v1/projects/demo-proj/zones/europe-west4-a",
								"status":      "RUNNING",
								"machineType": "https://www.googleapis.com/compute/v1/projects/demo-proj/zones/europe-west4-a/machineTypes/g2-standard-8",
							},
						},
					},
				},
			})
		default:
			http.Error(w, "bad token", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	tp := NewGCPTokenProvider()
	tp.storeCache(gcpTokenCacheKey(&config.GCPIAPConfig{}), cachedGCPToken{token: "test-token"})
	resolver := NewGCEResolver(tp)
	resolver.computeEndpoint = srv.URL + "/"

	if _, err := resolver.ListInstances(context.Background(), "   ", nil); err == nil {
		t.Fatal("expected error for empty GCP project")
	}

	got, err := resolver.ListInstances(context.Background(), "demo-proj", nil)
	if err != nil {
		t.Fatalf("ListInstances: %v", err)
	}
	mu.Lock()
	gotPages := pages
	mu.Unlock()
	if gotPages != 2 {
		t.Fatalf("pages fetched = %d, want 2", gotPages)
	}
	if len(got) != 4 {
		t.Fatalf("got %d instances, want 4: %+v", len(got), got)
	}

	// Deterministic sort: RUNNING first, then Name, then Zone.
	wantOrder := []struct {
		name, zone, status, mt, intIP, extIP string
	}{
		{"alpha-vm", "europe-west4-a", "RUNNING", "g2-standard-8", "", ""},
		{"alpha-vm", "us-central1-a", "RUNNING", "g2-standard-8", "10.1.0.5", ""},
		{"beta-vm", "us-west1-b", "RUNNING", "n2-standard-4", "10.0.0.3", "34.1.2.3"},
		{"z-stopped", "us-west1-b", "TERMINATED", "e2-medium", "10.0.0.2", ""},
	}
	for i, w := range wantOrder {
		g := got[i]
		if g.Name != w.name || g.Zone != w.zone || g.Project != "demo-proj" ||
			g.Status != w.status || g.MachineType != w.mt ||
			g.InternalIP != w.intIP || g.ExternalIP != w.extIP {
			t.Errorf("instance[%d] = %+v, want %+v", i, g, w)
		}
	}
}

func TestGCEResolverListInstances_RejectsInvalidInputsBeforeAuthOrHTTP(t *testing.T) {
	var (
		mu   sync.Mutex
		hits int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		http.Error(w, "should not be reached", http.StatusInternalServerError)
	}))
	defer srv.Close()

	// Empty token provider with no cached token and explicit bogus credentials
	// ensures validation must fail before touching credentials or HTTP.
	resolver := NewGCEResolver(NewGCPTokenProvider())
	resolver.computeEndpoint = srv.URL + "/"

	cases := []struct {
		name    string
		project string
		cfg     *config.GCPIAPConfig
	}{
		{name: "dotdot project", project: ".."},
		{name: "traversal project", project: "demo/../other"},
		{name: "dot project", project: "."},
		{name: "flag-like project", project: "-proj"},
		{name: "query injection project", project: "demo-proj?alt=json"},
		{name: "flag-like account", project: "demo-proj", cfg: &config.GCPIAPConfig{Account: "-bad"}},
		{name: "flag-like account with at", project: "demo-proj", cfg: &config.GCPIAPConfig{Account: "-bad@example.com"}},
		{name: "whitespace in account", project: "demo-proj", cfg: &config.GCPIAPConfig{Account: "alice bob@example.com"}},
		{name: "control char in account", project: "demo-proj", cfg: &config.GCPIAPConfig{Account: "alice@example.com\n"}},
		{name: "nul in credentialsFile", project: "demo-proj", cfg: &config.GCPIAPConfig{CredentialsFile: "/tmp/sa\x00.json"}},
		{name: "newline in credentialsFile", project: "demo-proj", cfg: &config.GCPIAPConfig{CredentialsFile: "/tmp/sa\n.json"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := resolver.ListInstances(context.Background(), tc.project, tc.cfg); err == nil {
				t.Fatalf("ListInstances(%q, %+v) succeeded, want validation error", tc.project, tc.cfg)
			}
		})
	}

	mu.Lock()
	gotHits := hits
	mu.Unlock()
	if gotHits != 0 {
		t.Fatalf("HTTP endpoint received %d requests for invalid inputs, want 0", gotHits)
	}
}

func testRSAPublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return pk
}

func testECDSAPublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return pk
}

func TestGCEResolverHostKeyAlgorithmsCustomPortAndCertAuthority(t *testing.T) {
	edKey := testPublicKey(t)
	rsaKey := testRSAPublicKey(t)
	ecdsaKey := testECDSAPublicKey(t)
	otherKey := testPublicKey(t)
	addr22 := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22}
	addr2222 := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 2222}

	t.Run("TOFU default prefers OpenSSH order starting with ssh-ed25519", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		r := NewGCEResolver(NewGCPTokenProvider())
		res := &resolvedGCEInstance{Instance: "vm-tofu", InstanceID: "1001"}
		got := r.HostKeyAlgorithms(res, 22)
		want := []string{
			ssh.KeyAlgoED25519,
			ssh.KeyAlgoECDSA256,
			ssh.KeyAlgoECDSA384,
			ssh.KeyAlgoECDSA521,
			ssh.KeyAlgoRSASHA512,
			ssh.KeyAlgoRSASHA256,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("HostKeyAlgorithms TOFU = %v, want %v", got, want)
		}
	})

	t.Run("GuestHostKeys RSA expands to rsa-sha2-512, rsa-sha2-256, ssh-rsa", func(t *testing.T) {
		r := NewGCEResolver(NewGCPTokenProvider())
		res := &resolvedGCEInstance{
			Instance:      "vm-guest-rsa",
			InstanceID:    "1002",
			GuestHostKeys: []ssh.PublicKey{rsaKey, ecdsaKey},
		}
		got := r.HostKeyAlgorithms(res, 22)
		want := []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA, ssh.KeyAlgoECDSA256}
		if !slices.Equal(got, want) {
			t.Fatalf("HostKeyAlgorithms GuestHostKeys = %v, want %v", got, want)
		}
	})

	t.Run("google_compute_known_hosts hashed host and custom port 2222", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		hashedHost := knownhosts.HashHostname("compute.2002")
		lines := strings.Join([]string{
			knownhosts.Line([]string{hashedHost}, edKey),
			knownhosts.Line([]string{"[compute.2002]:2222"}, rsaKey),
		}, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(sshDir, "google_compute_known_hosts"), []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}

		r := NewGCEResolver(NewGCPTokenProvider())
		res := &resolvedGCEInstance{Instance: "vm-custom-port", InstanceID: "2002"}

		if got := r.HostKeyAlgorithms(res, 22); !slices.Equal(got, []string{ssh.KeyAlgoED25519}) {
			t.Fatalf("HostKeyAlgorithms(22) = %v, want [ssh-ed25519]", got)
		}
		if got := r.HostKeyAlgorithms(res, 2222); !slices.Equal(got, []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}) {
			t.Fatalf("HostKeyAlgorithms(2222) = %v, want rsa-sha2 expansion", got)
		}

		cb2222 := r.HostKeyCallback(res, 2222)
		if err := cb2222("compute.2002:2222", addr2222, rsaKey); err != nil {
			t.Fatalf("HostKeyCallback(2222) rejected pinned RSA key: %v", err)
		}
		if err := cb2222("compute.2002:2222", addr2222, otherKey); err == nil {
			t.Fatal("HostKeyCallback(2222) accepted wrong key")
		}

		// Custom-port TOFU persists as [compute.<id>]:2222 in gcp_known_hosts.
		resTOFU := &resolvedGCEInstance{Instance: "vm-tofu-2222", InstanceID: "2003"}
		cbTOFU := r.HostKeyCallback(resTOFU, 2222)
		if err := cbTOFU("compute.2003:2222", addr2222, edKey); err != nil {
			t.Fatalf("TOFU port 2222 failed: %v", err)
		}
		khPath, err := sagittariusGCPKnownHostsPath()
		if err != nil {
			t.Fatal(err)
		}
		rawKH, err := os.ReadFile(khPath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawKH), "[compute.2003]:2222 ") {
			t.Fatalf("gcp_known_hosts missing [compute.2003]:2222 entry:\n%s", string(rawKH))
		}
		if err := cbTOFU("compute.2003:2222", addr2222, otherKey); err == nil {
			t.Fatal("expected TOFU port 2222 to reject changed host key")
		}
	})

	t.Run("cert-authority line does not fail plain host keys or poison HostKeyAlgorithms", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		caLine := "@cert-authority compute.3003 " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(rsaKey))) + "\n"
		if err := os.WriteFile(filepath.Join(sshDir, "google_compute_known_hosts"), []byte(caLine), 0o600); err != nil {
			t.Fatal(err)
		}

		r := NewGCEResolver(NewGCPTokenProvider())
		res := &resolvedGCEInstance{Instance: "vm-ca", InstanceID: "3003"}

		// CA-only entry must not pin RSA in HostKeyAlgorithms.
		algos := r.HostKeyAlgorithms(res, 22)
		if len(algos) == 0 || algos[0] != ssh.KeyAlgoED25519 {
			t.Fatalf("HostKeyAlgorithms with CA-only line = %v, want TOFU default starting with ssh-ed25519", algos)
		}

		// Plain host key should fall through to Sagittarius TOFU instead of hard-failing.
		cb := r.HostKeyCallback(res, 22)
		if err := cb("compute.3003:22", addr22, edKey); err != nil {
			t.Fatalf("plain host key failed against @cert-authority line: %v", err)
		}
		// Subsequent swap must still fail against the TOFU-pinned key.
		if err := cb("compute.3003:22", addr22, otherKey); err == nil {
			t.Fatal("expected changed key to fail after TOFU")
		}
	})
}

func TestGCEResolverOSLoginGetLoginProfileSkipImportFallbackAndQuotaProject(t *testing.T) {
	t.Setenv("GOOGLE_CLOUD_QUOTA_PROJECT", "")

	newBaseComputeServer := func(t *testing.T, onReq func(r *http.Request)) *httptest.Server {
		t.Helper()
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if onReq != nil {
				onReq(r)
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/projects/proj-osl/zones/us-central1-a/instances/vm-osl":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":   "909090",
					"name": "vm-osl",
					"zone": "https://www.googleapis.com/compute/v1/projects/proj-osl/zones/us-central1-a",
					"metadata": map[string]any{
						"items": []map[string]any{
							{"key": "enable-oslogin", "value": "TRUE"},
						},
					},
				})
			case "/projects/proj-osl":
				_ = json.NewEncoder(w).Encode(map[string]any{"name": "proj-osl"})
			default:
				http.NotFound(w, r)
			}
		}))
	}

	t.Run("skips ImportSshPublicKey when gcp_ed25519 already unexpired in GetLoginProfile and honors cfg.SSHUser", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		_, _, pubLine, err := ensureGCPSshKeyPair()
		if err != nil {
			t.Fatal(err)
		}

		var gotComputeQuota atomic.Value
		computeSrv := newBaseComputeServer(t, func(r *http.Request) {
			if qp := r.Header.Get("X-Goog-User-Project"); qp != "" {
				gotComputeQuota.Store(qp)
			}
		})
		defer computeSrv.Close()

		var importCalls atomic.Int32
		oslSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(r.URL.Path, "importSshPublicKey") {
				importCalls.Add(1)
				http.Error(w, "should not import", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "alice@example.com",
				"posixAccounts": []map[string]any{
					{"username": "alice_default", "primary": true},
				},
				"sshPublicKeys": map[string]any{
					"fp-1": map[string]any{
						"key":                pubLine,
						"expirationTimeUsec": strconv.FormatInt(time.Now().Add(time.Hour).UnixMicro(), 10),
					},
				},
			})
		}))
		defer oslSrv.Close()

		tp := NewGCPTokenProvider()
		cfg := &config.GCPIAPConfig{
			Project:  "proj-osl",
			Zone:     "us-central1-a",
			Instance: "vm-osl",
			Account:  "alice@example.com",
			SSHUser:  "custom_posix_user",
		}
		tp.storeCache(gcpTokenCacheKey(cfg), cachedGCPToken{
			token:        "tok",
			email:        "alice@example.com",
			quotaProject: "quota-proj-7",
		})

		resolver := NewGCEResolver(tp)
		resolver.computeEndpoint = computeSrv.URL + "/"
		resolver.osloginEndpoint = oslSrv.URL + "/"

		res, err := resolver.Resolve(context.Background(), cfg)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if importCalls.Load() != 0 {
			t.Fatalf("ImportSshPublicKey called %d times, want 0", importCalls.Load())
		}
		if res.SSHUser != "custom_posix_user" {
			t.Fatalf("SSHUser = %q, want custom_posix_user", res.SSHUser)
		}
		if qp, _ := gotComputeQuota.Load().(string); qp != "quota-proj-7" {
			t.Fatalf("X-Goog-User-Project on Compute = %q, want quota-proj-7", qp)
		}
	})

	t.Run("tolerates 403 on ImportSshPublicKey when GetLoginProfile succeeded with existing key and retries 32555940559 403 with project quota", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		computeSrv := newBaseComputeServer(t, nil)
		defer computeSrv.Close()

		existingKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(testPublicKey(t))))
		var getCalls, importCalls atomic.Int32
		oslSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(r.URL.Path, "importSshPublicKey") {
				importCalls.Add(1)
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"code": 403, "message": "caller lacks oslogin.importSshPublicKey"},
				})
				return
			}
			n := getCalls.Add(1)
			if n == 1 && r.Header.Get("X-Goog-User-Project") == "" {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{
						"code":    403,
						"message": "Cloud OS Login API has not been used in project 32555940559 before or it is disabled.",
					},
				})
				return
			}
			if r.Header.Get("X-Goog-User-Project") != "proj-osl" {
				http.Error(w, "expected X-Goog-User-Project=proj-osl on retry", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "bob@example.com",
				"posixAccounts": []map[string]any{
					{"username": "bob_example_com", "primary": true},
				},
				"sshPublicKeys": map[string]any{
					"existing-agent-key": map[string]any{
						"key": existingKey,
					},
				},
			})
		}))
		defer oslSrv.Close()

		tp := NewGCPTokenProvider()
		cfg := &config.GCPIAPConfig{
			Project:  "proj-osl",
			Zone:     "us-central1-a",
			Instance: "vm-osl",
			Account:  "bob@example.com",
		}
		tp.storeCache(gcpTokenCacheKey(cfg), cachedGCPToken{
			token: "tok",
			email: "bob@example.com",
		})

		resolver := NewGCEResolver(tp)
		resolver.computeEndpoint = computeSrv.URL + "/"
		resolver.osloginEndpoint = oslSrv.URL + "/"

		res, err := resolver.Resolve(context.Background(), cfg)
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		if res.SSHUser != "bob_example_com" {
			t.Fatalf("SSHUser = %q, want bob_example_com", res.SSHUser)
		}
		if getCalls.Load() != 2 || importCalls.Load() != 1 {
			t.Fatalf("getCalls=%d importCalls=%d, want 2 and 1", getCalls.Load(), importCalls.Load())
		}
	})
}

func TestGCEResolverPushExpiringInstanceSSHKeyHTTP412Retry(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)

	var getCalls, setCalls atomic.Int32
	computeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/projects/proj-412/zones/us-central1-a/instances/vm-412":
			n := getCalls.Add(1)
			fp := "fp-stale"
			if n >= 2 {
				fp = "fp-fresh"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":   "412412",
				"name": "vm-412",
				"metadata": map[string]any{
					"fingerprint": fp,
					"items":       []map[string]any{},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/projects/proj-412/zones/us-central1-a/instances/vm-412/setMetadata":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			n := setCalls.Add(1)
			if n == 1 || body["fingerprint"] != "fp-fresh" {
				w.WriteHeader(http.StatusPreconditionFailed)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"code": 412, "message": "fingerprint mismatch"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "op-412"})
		case r.Method == http.MethodPost && r.URL.Path == "/projects/proj-412/zones/us-central1-a/operations/op-412/wait":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "DONE"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer computeSrv.Close()

	_, _, pubLine, err := ensureGCPSshKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	tp := NewGCPTokenProvider()
	cfg := &config.GCPIAPConfig{
		Project:  "proj-412",
		Zone:     "us-central1-a",
		Instance: "vm-412",
		Account:  "alice@example.com",
	}
	tp.storeCache(gcpTokenCacheKey(cfg), cachedGCPToken{token: "tok", email: "alice@example.com"})

	resolver := NewGCEResolver(tp)
	resolver.computeEndpoint = computeSrv.URL + "/"

	res := &resolvedGCEInstance{
		Project:     "proj-412",
		Zone:        "us-central1-a",
		Instance:    "vm-412",
		SSHUser:     "alice",
		PubKeyEntry: pubLine,
	}
	if err := resolver.PushExpiringInstanceSSHKey(context.Background(), cfg, res); err != nil {
		t.Fatalf("PushExpiringInstanceSSHKey should succeed after 412 retry: %v", err)
	}
	if getCalls.Load() != 2 || setCalls.Load() != 2 {
		t.Fatalf("getCalls=%d setCalls=%d, want 2 and 2", getCalls.Load(), setCalls.Load())
	}
}

func TestDefaultGCPAccount(t *testing.T) {
	t.Setenv("CLOUDSDK_CORE_ACCOUNT", "")
	t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "")
	gcloudDir := filepath.Join(t.TempDir(), "gcloud")
	cfgDir := filepath.Join(gcloudDir, "configurations")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOUDSDK_CONFIG", gcloudDir)

	if err := os.WriteFile(filepath.Join(cfgDir, "config_default"), []byte("[core]\naccount = default@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := DefaultGCPAccount(); got != "default@example.com" {
		t.Fatalf("config_default account = %q, want default@example.com", got)
	}

	t.Setenv("CLOUDSDK_CORE_ACCOUNT", "env@example.com")
	if got := DefaultGCPAccount(); got != "env@example.com" {
		t.Fatalf("CLOUDSDK_CORE_ACCOUNT = %q, want env@example.com", got)
	}
}

func TestSanitizePosixUsernameAndEmailFallback(t *testing.T) {
	t.Parallel()

	userCases := []struct {
		in   string
		want string
	}{
		{"robs", "robs"},
		{"CORP\\alice", "alice"},
		{"DOMAIN\\SUB\\bob_1-dev", "bob_1-dev"},
		{"CORP\\Alice.Smith", ""},
		{"123numeric", ""},
		{"has space", ""},
		{strings.Repeat("a", 33), ""},
		{strings.Repeat("a", 32), strings.Repeat("a", 32)},
	}
	for _, tc := range userCases {
		t.Run("user/"+tc.in, func(t *testing.T) {
			if got := sanitizePosixUsername(tc.in); got != tc.want {
				t.Fatalf("sanitizePosixUsername(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	emailCases := []struct {
		in   string
		want string
	}{
		{"Alice.Smith+dev@example.com", "alice_smith_dev"},
		{"123user@example.com", "_123user"},
		{"", ""},
		{strings.Repeat("x", 40) + "@example.com", strings.Repeat("x", 32)},
	}
	for _, tc := range emailCases {
		t.Run("email/"+tc.in, func(t *testing.T) {
			if got := sanitizeEmailToPosixUsername(tc.in); got != tc.want {
				t.Fatalf("sanitizeEmailToPosixUsername(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
