package remote

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
	"google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/api/oslogin/v1"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

const (
	gceMetadataCacheTTL       = 5 * time.Minute
	gceKeyTTL                 = 24 * time.Hour
	gceSSHKeyDirName          = "ssh"
	gceSSHKeyFileName         = "gcp_ed25519"
	gceKnownHostsName         = "gcp_known_hosts"
	maxDiscoveredGCEInstances = 500
	gceListInstancesTimeout   = 30 * time.Second
	maxMetadataPushAttempts   = 2
	gcloudClientQuotaNumber   = "32555940559"
	maxKnownHostLineBytes     = 1024 * 1024
)

var (
	validPosixUserRe    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	nonGcloudUserCharRe = regexp.MustCompile(`[^a-z0-9_]`)
)

// staticProbeEd25519Key provides a deterministic dummy Ed25519 public key used
// only to query golang.org/x/crypto/ssh/knownhosts.New for pinned key types
// matching a host alias (including hashed |1|... and wildcard patterns).
var staticProbeEd25519Key = sync.OnceValue(func() ssh.PublicKey {
	priv := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	pk, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		panic(err)
	}
	return pk
})

// errDiscoveryLimitReached stops AggregatedList pagination cleanly once
// maxDiscoveredGCEInstances VMs have been collected.
var errDiscoveryLimitReached = errors.New("gce discovery limit reached")

// DiscoveredGCEInstance summarizes one Compute Engine VM returned by
// GCEResolver.ListInstances for generic IAP host discovery.
type DiscoveredGCEInstance struct {
	Name        string
	Zone        string
	Project     string
	Status      string
	MachineType string
	InternalIP  string
	ExternalIP  string
}

// DefaultGCPProject resolves a default GCP project ID from standard
// environment variables (`GOOGLE_CLOUD_PROJECT`, `GCLOUD_PROJECT`,
// `CLOUDSDK_CORE_PROJECT`) or the user's active gcloud configuration file
// (`~/.config/gcloud/configurations/config_<active>`). It never reads
// machine-specific or custom INI files.
func DefaultGCPProject() string {
	for _, envKey := range []string{"GOOGLE_CLOUD_PROJECT", "GCLOUD_PROJECT", "CLOUDSDK_CORE_PROJECT"} {
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			return v
		}
	}
	return readGcloudActiveCoreValue("project")
}

// DefaultGCPAccount resolves the active Google Cloud account email from
// `CLOUDSDK_CORE_ACCOUNT` or `[core] account` in the active gcloud
// configuration (`~/.config/gcloud/configurations/config_<active>`).
func DefaultGCPAccount() string {
	if v := strings.TrimSpace(os.Getenv("CLOUDSDK_CORE_ACCOUNT")); v != "" {
		return v
	}
	return readGcloudActiveCoreValue("account")
}

func readGcloudActiveCoreValue(key string) string {
	gcloudDir := resolveGcloudConfigDir()
	if gcloudDir == "" {
		return ""
	}
	activeName := strings.TrimSpace(os.Getenv("CLOUDSDK_ACTIVE_CONFIG_NAME"))
	if activeName == "" {
		if raw, err := os.ReadFile(filepath.Join(gcloudDir, "active_config")); err == nil {
			activeName = strings.TrimSpace(string(raw))
		}
	}
	if activeName == "" {
		activeName = "default"
	}
	if !isSafeGcloudConfigName(activeName) {
		return ""
	}
	return parseGcloudConfigCoreValue(filepath.Join(gcloudDir, "configurations", "config_"+activeName), key)
}

func resolveGcloudConfigDir() string {
	if envDir := strings.TrimSpace(os.Getenv("CLOUDSDK_CONFIG")); envDir != "" {
		return filepath.Clean(envDir)
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		cand := filepath.Join(home, ".config", "gcloud")
		if info, statErr := os.Stat(cand); statErr == nil && info.IsDir() {
			return cand
		}
	}
	if runtime.GOOS == "windows" {
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			cand := filepath.Join(appData, "gcloud")
			if info, statErr := os.Stat(cand); statErr == nil && info.IsDir() {
				return cand
			}
		}
	}
	return ""
}

func isSafeGcloudConfigName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\:`) {
		return false
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] == 0x7f {
			return false
		}
	}
	return true
}

func parseGcloudConfigCoreValue(cfgPath, key string) string {
	f, err := os.Open(cfgPath)
	if err != nil {
		return ""
	}
	defer func() {
		// Read-only configuration probe; close errors do not affect parsed value.
		_ = f.Close()
	}()
	sc := bufio.NewScanner(f)
	inCore := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section := strings.TrimSpace(line[1 : len(line)-1])
			inCore = strings.EqualFold(section, "core")
			continue
		}
		if !inCore {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// validateGCEListInputs rejects malformed project IDs, accounts, or credential
// file paths before initializing GCP credentials or making Compute Engine HTTP
// calls so path traversal, query injection, or flag-like values fail closed.
func validateGCEListInputs(project string, cfg *config.GCPIAPConfig) (string, error) {
	proj := strings.TrimSpace(project)
	if proj == "" {
		return "", errors.New("GCP project ID is required to discover Compute Engine instances")
	}
	probe := &config.GCPIAPConfig{
		Project:  proj,
		Instance: "probe",
	}
	if cfg != nil {
		probe.Account = cfg.Account
		probe.CredentialsFile = cfg.CredentialsFile
	}
	if err := config.ValidateGCPIAPConfig(probe); err != nil {
		return "", err
	}
	if proj == "." || strings.HasPrefix(proj, "-") {
		return "", fmt.Errorf("invalid gcp-iap project %q", project)
	}
	if cfg != nil {
		if hasASCIIControl(cfg.Account) {
			return "", fmt.Errorf("invalid gcp-iap account %q", cfg.Account)
		}
		if acc := strings.TrimSpace(cfg.Account); acc != "" && hasASCIIControlOrWhitespace(acc) {
			return "", fmt.Errorf("invalid gcp-iap account %q", cfg.Account)
		}
		if hasASCIIControl(cfg.CredentialsFile) {
			return "", fmt.Errorf("invalid gcp-iap credentialsFile")
		}
	}
	return proj, nil
}

func hasASCIIControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func hasASCIIControlOrWhitespace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// ListInstances lists Compute Engine VMs across all zones in project using the
// caller's standard GCP credentials. Results are bounded to 500 instances and
// sorted deterministically with RUNNING instances first, then by Name and Zone.
func (r *GCEResolver) ListInstances(ctx context.Context, project string, cfg *config.GCPIAPConfig) ([]DiscoveredGCEInstance, error) {
	proj, err := validateGCEListInputs(project, cfg)
	if err != nil {
		return nil, err
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, gceListInstancesTimeout)
		defer cancel()
	}

	svc, err := r.newComputeService(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("init Compute Engine client: %w", err)
	}

	req := svc.Instances.AggregatedList(proj).
		ReturnPartialSuccess(true).
		Context(ctx)

	out := make([]DiscoveredGCEInstance, 0, 32)
	err = req.Pages(ctx, func(list *compute.InstanceAggregatedList) error {
		if list == nil {
			return nil
		}
		for scope, scoped := range list.Items {
			for _, inst := range scoped.Instances {
				if inst == nil || strings.TrimSpace(inst.Name) == "" {
					continue
				}
				zone := zoneBasename(inst.Zone)
				if zone == "" {
					zone = strings.TrimPrefix(scope, "zones/")
				}
				var internalIP, externalIP string
				if len(inst.NetworkInterfaces) > 0 && inst.NetworkInterfaces[0] != nil {
					ni := inst.NetworkInterfaces[0]
					internalIP = strings.TrimSpace(ni.NetworkIP)
					for _, ac := range ni.AccessConfigs {
						if ac != nil && strings.TrimSpace(ac.NatIP) != "" {
							externalIP = strings.TrimSpace(ac.NatIP)
							break
						}
					}
				}
				out = append(out, DiscoveredGCEInstance{
					Name:        strings.TrimSpace(inst.Name),
					Zone:        zone,
					Project:     proj,
					Status:      strings.TrimSpace(inst.Status),
					MachineType: zoneBasename(inst.MachineType),
					InternalIP:  internalIP,
					ExternalIP:  externalIP,
				})
				if len(out) >= maxDiscoveredGCEInstances {
					return errDiscoveryLimitReached
				}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errDiscoveryLimitReached) {
		return nil, fmt.Errorf("list Compute Engine instances in project %q: %w", proj, err)
	}

	slices.SortFunc(out, func(a, b DiscoveredGCEInstance) int {
		aRun := strings.EqualFold(a.Status, "RUNNING")
		bRun := strings.EqualFold(b.Status, "RUNNING")
		if aRun != bRun {
			if aRun {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Zone, b.Zone)
	})
	return out, nil
}

// resolvedGCEInstance captures resolved Compute Engine instance routing, auth
// posture, and host verification keys for one IAP target.
type resolvedGCEInstance struct {
	Project               string
	Zone                  string
	Instance              string
	InstanceID            string
	NIC                   string
	SSHUser               string
	OSLoginEnabled        bool
	GuestAttributesEnable bool
	OSLoginUser           string
	PubKeyEntry           string
	SagSigner             ssh.Signer
	GCESigner             ssh.Signer
	GCEPubKey             ssh.PublicKey
	Signers               []ssh.Signer
	GuestHostKeys         []ssh.PublicKey
	ProjectsGetErr        error
	FetchedAt             time.Time
}

// GCEResolver resolves GCE zone, OS Login / metadata SSH credentials, and
// instance host keys for native IAP SSH connections.
type GCEResolver struct {
	tokens *GCPTokenProvider
	now    func() time.Time

	computeEndpoint string
	osloginEndpoint string

	mu    sync.Mutex
	cache map[string]*resolvedGCEInstance

	hostKeyMu sync.Mutex
}

// NewGCEResolver builds a GCE metadata/OS Login resolver backed by tokens.
func NewGCEResolver(tokens *GCPTokenProvider) *GCEResolver {
	if tokens == nil {
		tokens = NewGCPTokenProvider()
	}
	return &GCEResolver{
		tokens: tokens,
		now:    time.Now,
		cache:  make(map[string]*resolvedGCEInstance),
	}
}

func (r *GCEResolver) newComputeService(ctx context.Context, cfg *config.GCPIAPConfig) (*compute.Service, error) {
	opts := []option.ClientOption{
		option.WithTokenSource(r.tokens.TokenSource(ctx, cfg)),
	}
	if qp := r.tokens.QuotaProject(ctx, cfg); qp != "" {
		opts = append(opts, option.WithQuotaProject(qp))
	}
	if r.computeEndpoint != "" {
		opts = append(opts, option.WithEndpoint(r.computeEndpoint))
	}
	return compute.NewService(ctx, opts...)
}

func (r *GCEResolver) newOSLoginService(ctx context.Context, cfg *config.GCPIAPConfig, quotaProjectOverride string) (*oslogin.Service, error) {
	opts := []option.ClientOption{
		option.WithTokenSource(r.tokens.TokenSource(ctx, cfg)),
	}
	qp := strings.TrimSpace(quotaProjectOverride)
	if qp == "" {
		qp = r.tokens.QuotaProject(ctx, cfg)
	}
	if qp != "" {
		opts = append(opts, option.WithQuotaProject(qp))
	}
	if r.osloginEndpoint != "" {
		opts = append(opts, option.WithEndpoint(r.osloginEndpoint))
	}
	return oslogin.NewService(ctx, opts...)
}

func isHTTPStatus(err error, code int) bool {
	if err == nil {
		return false
	}
	gErr, ok := errors.AsType[*googleapi.Error](err)
	return ok && gErr.Code == code
}

func isGcloudQuotaProject403(err error) bool {
	if err == nil {
		return false
	}
	if gErr, ok := errors.AsType[*googleapi.Error](err); ok && gErr.Code == http.StatusForbidden {
		return strings.Contains(gErr.Message, gcloudClientQuotaNumber) || strings.Contains(gErr.Body, gcloudClientQuotaNumber)
	}
	return false
}

// gcpSSHKeyMu serializes first-run Ed25519 keypair reads/generation on
// ~/.sagittarius/ssh/gcp_ed25519 so concurrent IAP dials never observe a
// half-written PEM file or clobber each other's generated keys.
var gcpSSHKeyMu sync.Mutex

func normalizedIAPNIC(nic string) string {
	n := strings.TrimSpace(nic)
	if n == "" {
		return "nic0"
	}
	return n
}

func normalizedIAPCredentialsFile(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	return filepath.Clean(trimmed)
}

func gceResolverCacheKey(cfg *config.GCPIAPConfig) string {
	return strings.Join([]string{
		strings.TrimSpace(cfg.Project),
		strings.TrimSpace(cfg.Zone),
		strings.TrimSpace(cfg.Instance),
		strings.ToLower(strings.TrimSpace(cfg.Account)),
		strings.TrimSpace(cfg.SSHUser),
		normalizedIAPNIC(cfg.NIC),
		normalizedIAPCredentialsFile(cfg.CredentialsFile),
	}, "\x00")
}

// Invalidate removes cached GCE instance metadata matching cfg.
func (r *GCEResolver) Invalidate(cfg *config.GCPIAPConfig) {
	if cfg == nil {
		return
	}
	key := gceResolverCacheKey(cfg)
	r.mu.Lock()
	delete(r.cache, key)
	r.mu.Unlock()
}

// Resolve prepares the zone, SSH username, SSH signers, and host-key verifier
// for an IAP Compute Engine connection.
func (r *GCEResolver) Resolve(ctx context.Context, cfg *config.GCPIAPConfig) (*resolvedGCEInstance, error) {
	if cfg == nil {
		return nil, errors.New("gcp-iap configuration is required")
	}
	key := gceResolverCacheKey(cfg)
	r.mu.Lock()
	if cached, ok := r.cache[key]; ok && r.now().Sub(cached.FetchedAt) < gceMetadataCacheTTL {
		cp := *cached
		cp.Signers = append([]ssh.Signer(nil), cached.Signers...)
		cp.GuestHostKeys = append([]ssh.PublicKey(nil), cached.GuestHostKeys...)
		r.mu.Unlock()
		return &cp, nil
	}
	r.mu.Unlock()

	computeSvc, err := r.newComputeService(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("init Compute Engine client: %w", err)
	}

	zone := strings.TrimSpace(cfg.Zone)
	var inst *compute.Instance
	if zone == "" {
		zone, inst, err = discoverInstanceZone(ctx, computeSvc, cfg.Project, cfg.Instance)
		if err != nil {
			return nil, err
		}
	} else {
		inst, err = computeSvc.Instances.Get(cfg.Project, zone, cfg.Instance).Context(ctx).Do()
		if err != nil {
			return nil, fmt.Errorf("fetch instance %s/%s/%s: %w", cfg.Project, zone, cfg.Instance, err)
		}
	}

	proj, projErr := computeSvc.Projects.Get(cfg.Project).Context(ctx).Do()
	var projItems []*compute.MetadataItems
	if projErr == nil && proj != nil && proj.CommonInstanceMetadata != nil {
		projItems = proj.CommonInstanceMetadata.Items
	}
	var instItems []*compute.MetadataItems
	if inst.Metadata != nil {
		instItems = inst.Metadata.Items
	}

	osLoginEnabled := resolveMetadataBool(instItems, projItems, "enable-oslogin")
	guestAttrsEnabled := resolveMetadataBool(instItems, projItems, "enable-guest-attributes")

	nic := strings.TrimSpace(cfg.NIC)
	if nic == "" {
		nic = "nic0"
		if len(inst.NetworkInterfaces) > 0 && strings.TrimSpace(inst.NetworkInterfaces[0].Name) != "" {
			nic = strings.TrimSpace(inst.NetworkInterfaces[0].Name)
		}
	}

	keyPath, signer, pubAuthorized, err := ensureGCPSshKeyPair()
	if err != nil {
		return nil, err
	}
	gceSigner := loadUnencryptedGCESigner()
	gcePubKey := loadGCEPublicKey()
	if gcePubKey == nil && gceSigner != nil {
		gcePubKey = gceSigner.PublicKey()
	}

	var guestKeys []ssh.PublicKey
	if guestAttrsEnabled {
		guestKeys, _ = fetchGuestAttributeHostKeys(ctx, computeSvc, cfg.Project, zone, cfg.Instance)
	}

	res := &resolvedGCEInstance{
		Project:               cfg.Project,
		Zone:                  zone,
		Instance:              cfg.Instance,
		InstanceID:            strconv.FormatUint(inst.Id, 10),
		NIC:                   nic,
		OSLoginEnabled:        osLoginEnabled,
		GuestAttributesEnable: guestAttrsEnabled,
		PubKeyEntry:           strings.TrimSpace(pubAuthorized),
		SagSigner:             signer,
		GCESigner:             gceSigner,
		GCEPubKey:             gcePubKey,
		GuestHostKeys:         guestKeys,
		ProjectsGetErr:        projErr,
		FetchedAt:             r.now(),
	}

	if osLoginEnabled {
		accountEmail, eErr := r.tokens.AccountEmail(ctx, cfg)
		if eErr != nil {
			return nil, eErr
		}
		oslSvc, oErr := r.newOSLoginService(ctx, cfg, "")
		if oErr != nil {
			return nil, fmt.Errorf("init OS Login client: %w", oErr)
		}
		usedProjectQuota := false
		profile, pErr := oslSvc.Users.GetLoginProfile("users/" + accountEmail).ProjectId(cfg.Project).Context(ctx).Do()
		if isGcloudQuotaProject403(pErr) && strings.TrimSpace(cfg.Project) != "" {
			if retrySvc, rErr := r.newOSLoginService(ctx, cfg, cfg.Project); rErr == nil {
				oslSvc = retrySvc
				usedProjectQuota = true
				profile, pErr = oslSvc.Users.GetLoginProfile("users/" + accountEmail).ProjectId(cfg.Project).Context(ctx).Do()
			}
		}

		needImport := pErr != nil || !osLoginProfileHasUnexpiredKey(profile, r.now(), signer.PublicKey(), gcePubKey)
		if needImport {
			importKey := &oslogin.SshPublicKey{
				Key:                res.PubKeyEntry,
				ExpirationTimeUsec: r.now().Add(gceKeyTTL).UnixMicro(),
			}
			importResp, iErr := oslSvc.Users.ImportSshPublicKey("users/"+accountEmail, importKey).ProjectId(cfg.Project).Context(ctx).Do()
			if isGcloudQuotaProject403(iErr) && !usedProjectQuota && strings.TrimSpace(cfg.Project) != "" {
				if retrySvc, rErr := r.newOSLoginService(ctx, cfg, cfg.Project); rErr == nil {
					oslSvc = retrySvc
					importResp, iErr = oslSvc.Users.ImportSshPublicKey("users/"+accountEmail, importKey).ProjectId(cfg.Project).Context(ctx).Do()
				}
			}
			if iErr != nil {
				canFallback := isHTTPStatus(iErr, http.StatusForbidden) &&
					pErr == nil && profile != nil &&
					resolveOSLoginSSHUser(profile, cfg.SSHUser) != "" &&
					(hasAnyUnexpiredOSLoginKey(profile, r.now()) || gceSigner != nil || gcePubKey != nil)
				if !canFallback {
					return nil, fmt.Errorf("OS Login importSshPublicKey for %s: %w", accountEmail, iErr)
				}
			} else if importResp != nil && importResp.LoginProfile != nil {
				profile = importResp.LoginProfile
			}
		}

		posixUser := resolveOSLoginSSHUser(profile, cfg.SSHUser)
		if posixUser == "" {
			return nil, fmt.Errorf("OS Login profile for %s has no POSIX username", accountEmail)
		}
		res.SSHUser = posixUser
		res.OSLoginUser = posixUser
		res.Signers = collectOSLoginSigners(signer, gceSigner)
	} else {
		posixUser := strings.TrimSpace(cfg.SSHUser)
		if posixUser == "" {
			if cur, uErr := user.Current(); uErr == nil && strings.TrimSpace(cur.Username) != "" {
				posixUser = sanitizePosixUsername(cur.Username)
			}
		}
		if posixUser == "" {
			email := strings.TrimSpace(cfg.Account)
			if email == "" {
				email = DefaultGCPAccount()
			}
			if email == "" {
				email, _ = r.tokens.AccountEmail(ctx, cfg)
			}
			posixUser = sanitizeEmailToPosixUsername(email)
		}
		if posixUser == "" {
			return nil, fmt.Errorf("could not determine POSIX SSH username for non-OS-Login VM %s (set iap.sshUser)", cfg.Instance)
		}
		res.SSHUser = posixUser
		res.Signers = collectNonOSLoginSigners(keyPath, signer, gceSigner)
	}

	r.mu.Lock()
	r.cache[key] = res
	r.mu.Unlock()
	return res, nil
}

// PushExpiringInstanceSSHKey adds a 24-hour expiring google-ssh public key to
// the instance's `ssh-keys` metadata when OS Login is disabled and existing
// keys were rejected. It retries once on HTTP 412 fingerprint conflicts by
// re-fetching the latest instance metadata.
func (r *GCEResolver) PushExpiringInstanceSSHKey(ctx context.Context, cfg *config.GCPIAPConfig, res *resolvedGCEInstance) error {
	if res == nil || res.OSLoginEnabled {
		return nil
	}
	computeSvc, err := r.newComputeService(ctx, cfg)
	if err != nil {
		return fmt.Errorf("init Compute Engine client for metadata ssh key push: %w", err)
	}
	ownerEmail := strings.TrimSpace(cfg.Account)
	if ownerEmail == "" {
		ownerEmail, _ = r.tokens.AccountEmail(ctx, cfg)
	}
	if ownerEmail == "" {
		ownerEmail = res.SSHUser
	}

	type googleSSHMeta struct {
		UserName string `json:"userName"`
		ExpireOn string `json:"expireOn"`
	}
	metaJSON, err := json.Marshal(googleSSHMeta{
		UserName: ownerEmail,
		ExpireOn: r.now().UTC().Add(gceKeyTTL).Format("2006-01-02T15:04:05+0000"),
	})
	if err != nil {
		return err
	}
	// Match GCE accounts daemon format: "<user>:<type> <b64> google-ssh {json}".
	fields := strings.Fields(res.PubKeyEntry)
	if len(fields) < 2 {
		return errors.New("invalid SSH public key format")
	}
	newEntry := fmt.Sprintf("%s:%s %s google-ssh %s", res.SSHUser, fields[0], fields[1], string(metaJSON))

	for attempt := range maxMetadataPushAttempts {
		inst, err := computeSvc.Instances.Get(res.Project, res.Zone, res.Instance).Context(ctx).Do()
		if err != nil {
			return fmt.Errorf("re-fetch instance %s/%s/%s metadata: %w", res.Project, res.Zone, res.Instance, err)
		}

		md := inst.Metadata
		if md == nil {
			md = &compute.Metadata{}
		}
		updated := false
		now := r.now().UTC()
		for _, item := range md.Items {
			if item.Key == "ssh-keys" {
				existing := ""
				if item.Value != nil {
					existing = *item.Value
				}
				next := pruneAndAppendSSHKeys(existing, res.SSHUser, fields[0], fields[1], newEntry, now)
				item.Value = &next
				updated = true
				break
			}
		}
		if !updated {
			md.Items = append(md.Items, &compute.MetadataItems{
				Key:   "ssh-keys",
				Value: &newEntry,
			})
		}
		op, err := computeSvc.Instances.SetMetadata(res.Project, res.Zone, res.Instance, md).Context(ctx).Do()
		if err != nil {
			if attempt+1 < maxMetadataPushAttempts && isHTTPStatus(err, http.StatusPreconditionFailed) {
				continue
			}
			return fmt.Errorf("compute instances.setMetadata ssh-keys: %w", err)
		}
		if op != nil && op.Name != "" {
			waitCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			_, _ = computeSvc.ZoneOperations.Wait(res.Project, res.Zone, op.Name).Context(waitCtx).Do()
		}
		return nil
	}
	return nil
}

func normalizeIAPPort(port int) int {
	if port <= 0 {
		return 22
	}
	return port
}

// HostKeyAlgorithms selects the SSH host-key KEX algorithms for res at port so
// servers offering multiple key types (for example Ubuntu 24.04 OpenSSH 9.6
// offering ECDSA + Ed25519 + RSA) negotiate the key type pinned in Guest
// Attributes, ~/.ssh/google_compute_known_hosts, or ~/.sagittarius/ssh/gcp_known_hosts.
// When no key is pinned yet, it returns an OpenSSH-aligned preference order
// with ssh-ed25519 first.
func (r *GCEResolver) HostKeyAlgorithms(res *resolvedGCEInstance, port int) []string {
	defaultAlgos := []string{
		ssh.KeyAlgoED25519,
		ssh.KeyAlgoECDSA256,
		ssh.KeyAlgoECDSA384,
		ssh.KeyAlgoECDSA521,
		ssh.KeyAlgoRSASHA512,
		ssh.KeyAlgoRSASHA256,
	}
	if res == nil {
		return defaultAlgos
	}

	var pinnedTypes []string
	if len(res.GuestHostKeys) > 0 {
		for _, gk := range res.GuestHostKeys {
			if gk != nil {
				pinnedTypes = append(pinnedTypes, gk.Type())
			}
		}
	} else {
		port = normalizeIAPPort(port)
		aliasAddr := net.JoinHostPort("compute."+res.InstanceID, strconv.Itoa(port))
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			gKh := filepath.Join(home, ".ssh", "google_compute_known_hosts")
			pinnedTypes = probeKnownHostKeyTypes(gKh, aliasAddr)
		}
		if len(pinnedTypes) == 0 {
			r.hostKeyMu.Lock()
			khPath, err := sagittariusGCPKnownHostsPath()
			if err == nil {
				pinnedTypes = probeKnownHostKeyTypes(khPath, aliasAddr)
			}
			r.hostKeyMu.Unlock()
		}
	}

	if len(pinnedTypes) == 0 {
		return defaultAlgos
	}
	return expandHostKeyAlgorithms(pinnedTypes)
}

func expandHostKeyAlgorithms(keyTypes []string) []string {
	seen := make(map[string]struct{}, len(keyTypes)+2)
	out := make([]string, 0, len(keyTypes)+2)
	add := func(algo string) {
		if algo == "" {
			return
		}
		if _, exists := seen[algo]; exists {
			return
		}
		seen[algo] = struct{}{}
		out = append(out, algo)
	}
	for _, kt := range keyTypes {
		switch kt {
		case ssh.KeyAlgoRSA:
			add(ssh.KeyAlgoRSASHA512)
			add(ssh.KeyAlgoRSASHA256)
			add(ssh.KeyAlgoRSA)
		case ssh.KeyAlgoED25519:
			add(ssh.KeyAlgoED25519)
		default:
			add(kt)
		}
	}
	return out
}

// HostKeyCallback verifies the remote SSH server host key via (1) Compute Engine
// Guest Attributes hostkeys/, (2) ~/.ssh/google_compute_known_hosts, or (3) TOFU
// persistence in ~/.sagittarius/ssh/gcp_known_hosts keyed by immutable instanceID
// and normalized port (`compute.<id>` for port 22, `[compute.<id>]:<port>` otherwise).
func (r *GCEResolver) HostKeyCallback(res *resolvedGCEInstance, port int) ssh.HostKeyCallback {
	port = normalizeIAPPort(port)
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		// 1. Authoritative Compute Guest Attributes host keys when present.
		for _, gk := range res.GuestHostKeys {
			if keysEqual(gk, key) {
				return nil
			}
		}
		if len(res.GuestHostKeys) > 0 {
			return fmt.Errorf("host key mismatch for GCE instance %s (compute.%s): presented key does not match Guest Attributes hostkeys/", res.Instance, res.InstanceID)
		}

		aliasAddr := net.JoinHostPort("compute."+res.InstanceID, strconv.Itoa(port))
		aliasHost := knownhosts.Normalize(aliasAddr)
		// Pass a single-colon host:port net.Addr matching compute.<instanceID>
		// so knownhosts.New always parses remote.String() via net.SplitHostPort
		// and stays consistent with gcloud's google_compute_known_hosts format.
		aliasRemote := iapAddr{label: aliasAddr}

		// 2. Existing ~/.ssh/google_compute_known_hosts (read-only compatibility with gcloud).
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			gKh := filepath.Join(home, ".ssh", "google_compute_known_hosts")
			if matched, vErr := checkKnownHostsFile(gKh, aliasAddr, aliasRemote, key); matched || vErr != nil {
				return vErr
			}
		}

		// 3. Dedicated Sagittarius TOFU known_hosts keyed by immutable compute.<id>.
		r.hostKeyMu.Lock()
		defer r.hostKeyMu.Unlock()

		khPath, err := sagittariusGCPKnownHostsPath()
		if err != nil {
			return err
		}
		if matched, vErr := checkKnownHostsFile(khPath, aliasAddr, aliasRemote, key); matched || vErr != nil {
			return vErr
		}
		return appendKnownHostLine(khPath, aliasHost, key)
	}
}

func discoverInstanceZone(ctx context.Context, svc *compute.Service, project, instance string) (string, *compute.Instance, error) {
	req := svc.Instances.AggregatedList(project).
		Filter(fmt.Sprintf(`name eq "%s"`, instance)).
		ReturnPartialSuccess(true).
		Context(ctx)

	var matches []*compute.Instance
	var matchedZones []string
	err := req.Pages(ctx, func(list *compute.InstanceAggregatedList) error {
		for scope, scoped := range list.Items {
			for _, inst := range scoped.Instances {
				if inst != nil && inst.Name == instance {
					zone := zoneBasename(inst.Zone)
					if zone == "" {
						zone = strings.TrimPrefix(scope, "zones/")
					}
					matches = append(matches, inst)
					matchedZones = append(matchedZones, zone)
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", nil, fmt.Errorf("discover zone for instance %q in project %q: %w", instance, project, err)
	}
	switch len(matches) {
	case 0:
		return "", nil, fmt.Errorf("instance %q not found in any zone of project %q", instance, project)
	case 1:
		return matchedZones[0], matches[0], nil
	default:
		return "", nil, fmt.Errorf("instance %q exists in multiple zones (%s) of project %q; specify zone explicitly",
			instance, strings.Join(matchedZones, ", "), project)
	}
}

func zoneBasename(zoneURL string) string {
	idx := strings.LastIndex(zoneURL, "/")
	if idx >= 0 {
		return zoneURL[idx+1:]
	}
	return strings.TrimSpace(zoneURL)
}

func resolveMetadataBool(instItems, projItems []*compute.MetadataItems, key string) bool {
	if val, ok := findMetadataValue(instItems, key); ok {
		return strings.EqualFold(val, "true") || val == "1"
	}
	if val, ok := findMetadataValue(projItems, key); ok {
		return strings.EqualFold(val, "true") || val == "1"
	}
	return false
}

func findMetadataValue(items []*compute.MetadataItems, key string) (string, bool) {
	for _, it := range items {
		if it != nil && strings.EqualFold(it.Key, key) && it.Value != nil {
			return strings.TrimSpace(*it.Value), true
		}
	}
	return "", false
}

func fetchGuestAttributeHostKeys(ctx context.Context, svc *compute.Service, project, zone, instance string) ([]ssh.PublicKey, error) {
	resp, err := svc.Instances.GetGuestAttributes(project, zone, instance).QueryPath("hostkeys/").Context(ctx).Do()
	if err != nil || resp == nil || resp.QueryValue == nil {
		return nil, err
	}
	var keys []ssh.PublicKey
	for _, item := range resp.QueryValue.Items {
		if item == nil {
			continue
		}
		val := strings.TrimSpace(item.Value)
		if val == "" {
			continue
		}
		line := val
		if !strings.Contains(line, " ") && strings.TrimSpace(item.Key) != "" {
			line = strings.TrimSpace(item.Key) + " " + val
		}
		if pk, _, _, _, pErr := ssh.ParseAuthorizedKey([]byte(line)); pErr == nil {
			keys = append(keys, pk)
		}
	}
	return keys, nil
}

func resolveOSLoginSSHUser(profile *oslogin.LoginProfile, override string) string {
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		return trimmed
	}
	if profile == nil {
		return ""
	}
	for _, acc := range profile.PosixAccounts {
		if acc != nil && acc.Primary && strings.TrimSpace(acc.Username) != "" {
			return strings.TrimSpace(acc.Username)
		}
	}
	for _, acc := range profile.PosixAccounts {
		if acc != nil && strings.TrimSpace(acc.Username) != "" {
			return strings.TrimSpace(acc.Username)
		}
	}
	return ""
}

func osLoginProfileHasUnexpiredKey(profile *oslogin.LoginProfile, now time.Time, candidates ...ssh.PublicKey) bool {
	if profile == nil || len(profile.SshPublicKeys) == 0 {
		return false
	}
	nowUsec := now.UnixMicro()
	for _, spk := range profile.SshPublicKeys {
		if spk.ExpirationTimeUsec > 0 && spk.ExpirationTimeUsec <= nowUsec {
			continue
		}
		pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(spk.Key)))
		if err != nil {
			continue
		}
		for _, cand := range candidates {
			if cand != nil && keysEqual(pk, cand) {
				return true
			}
		}
	}
	return false
}

func hasAnyUnexpiredOSLoginKey(profile *oslogin.LoginProfile, now time.Time) bool {
	if profile == nil || len(profile.SshPublicKeys) == 0 {
		return false
	}
	nowUsec := now.UnixMicro()
	for _, spk := range profile.SshPublicKeys {
		if spk.ExpirationTimeUsec > 0 && spk.ExpirationTimeUsec <= nowUsec {
			continue
		}
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(spk.Key))); err == nil {
			return true
		}
	}
	return false
}

func sanitizePosixUsername(u string) string {
	if idx := strings.LastIndexByte(u, '\\'); idx >= 0 {
		u = u[idx+1:]
	}
	u = strings.TrimSpace(u)
	if validPosixUserRe.MatchString(u) {
		return u
	}
	return ""
}

// sanitizeEmailToPosixUsername derives a valid POSIX username from a Google
// account email using gcloud's convention (lowercase local part, non-[a-z0-9_]
// replaced with '_', leading digit prefixed with '_', capped at 32 chars).
func sanitizeEmailToPosixUsername(email string) string {
	local := strings.TrimSpace(email)
	if local == "" {
		return ""
	}
	if at := strings.IndexByte(local, '@'); at >= 0 {
		local = local[:at]
	}
	local = strings.ToLower(strings.TrimSpace(local))
	if local == "" {
		return ""
	}
	sanitized := nonGcloudUserCharRe.ReplaceAllString(local, "_")
	if sanitized == "" {
		return ""
	}
	if sanitized[0] >= '0' && sanitized[0] <= '9' {
		sanitized = "_" + sanitized
	}
	if len(sanitized) > 32 {
		sanitized = sanitized[:32]
	}
	if validPosixUserRe.MatchString(sanitized) {
		return sanitized
	}
	return ""
}

// pruneAndAppendSSHKeys removes expired `google-ssh` metadata lines (expireOn
// strictly before now) and any prior lines matching (newUser, newKeyType,
// newKeyBlob) before appending newEntry so repeated metadata pushes do not
// accumulate unbounded ssh-keys entries.
func pruneAndAppendSSHKeys(existing, newUser, newKeyType, newKeyBlob, newEntry string, now time.Time) string {
	var kept []string
	for rawLine := range strings.SplitSeq(existing, "\n") {
		line := strings.TrimSpace(strings.TrimRight(rawLine, "\r"))
		if line == "" {
			continue
		}
		if shouldPruneInstanceSSHKeyLine(line, newUser, newKeyType, newKeyBlob, now) {
			continue
		}
		kept = append(kept, line)
	}
	kept = append(kept, newEntry)
	return strings.Join(kept, "\n")
}

func shouldPruneInstanceSSHKeyLine(line, newUser, newKeyType, newKeyBlob string, now time.Time) bool {
	lineUser, rest, hasColon := strings.Cut(line, ":")
	if !hasColon {
		return false
	}
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return false
	}
	keyType, keyBlob := fields[0], fields[1]
	if lineUser == newUser && keyType == newKeyType && keyBlob == newKeyBlob {
		return true
	}
	if len(fields) >= 4 && fields[2] == "google-ssh" {
		if _, afterMarker, ok := strings.Cut(rest, "google-ssh"); ok {
			var meta struct {
				ExpireOn string `json:"expireOn"`
			}
			if err := json.Unmarshal([]byte(strings.TrimSpace(afterMarker)), &meta); err == nil && strings.TrimSpace(meta.ExpireOn) != "" {
				if exp, pErr := parseGoogleSSHExpireOn(meta.ExpireOn); pErr == nil && exp.Before(now) {
					return true
				}
			}
		}
	}
	return false
}

func parseGoogleSSHExpireOn(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{"2006-01-02T15:04:05-0700", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized google-ssh expireOn %q", raw)
}

func ensureGCPSshKeyPair() (privPath string, signer ssh.Signer, pubLine string, err error) {
	gcpSSHKeyMu.Lock()
	defer gcpSSHKeyMu.Unlock()

	home, err := storage.EnsureGlobalHome()
	if err != nil {
		return "", nil, "", fmt.Errorf("resolve sagittarius home for SSH keys: %w", err)
	}
	sshDir := filepath.Join(home, gceSSHKeyDirName)
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		return "", nil, "", fmt.Errorf("create %s: %w", sshDir, err)
	}
	privPath = filepath.Join(sshDir, gceSSHKeyFileName)
	pubPath := privPath + ".pub"

	rawPriv, rErr := os.ReadFile(privPath)
	if rErr == nil {
		s, pErr := ssh.ParsePrivateKey(rawPriv)
		if pErr == nil {
			authLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey())))
			if rawPub, _ := os.ReadFile(pubPath); len(rawPub) > 0 {
				authLine = strings.TrimSpace(string(rawPub))
			}
			return privPath, s, authLine, nil
		}
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, "", fmt.Errorf("generate gcp ed25519 key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "sagittarius-gcp-iap")
	if err != nil {
		return "", nil, "", fmt.Errorf("marshal gcp ed25519 private key: %w", err)
	}
	privPEM := pem.EncodeToMemory(block)
	if err := writeFileAtomicMode(privPath, privPEM, 0o600); err != nil {
		return "", nil, "", fmt.Errorf("write %s: %w", privPath, err)
	}
	signer, err = ssh.NewSignerFromKey(priv)
	if err != nil {
		return "", nil, "", err
	}
	pubLine = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " sagittarius-gcp-iap"
	if err := writeFileAtomicMode(pubPath, []byte(pubLine+"\n"), 0o644); err != nil {
		return "", nil, "", fmt.Errorf("write %s: %w", pubPath, err)
	}
	return privPath, signer, pubLine, nil
}

// writeFileAtomicMode writes data to a sibling temp file, enforces perm via
// os.Chmod before revealing the file, and atomically renames it into dst.
func writeFileAtomicMode(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := os.Chmod(tmpPath, perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func loadUnencryptedGCESigner() ssh.Signer {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	gceKey := filepath.Join(home, ".ssh", "google_compute_engine")
	raw, err := os.ReadFile(gceKey)
	if err != nil {
		return nil
	}
	s, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		return nil
	}
	return s
}

// loadGCEPublicKey reads ~/.ssh/google_compute_engine.pub so a passphrase-protected
// GCE private key unlocked inside ssh-agent can be matched and promoted ahead of
// unrelated agent keys before sshd's MaxAuthTries=6 cutoff.
func loadGCEPublicKey() ssh.PublicKey {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(home, ".ssh", "google_compute_engine.pub"))
	if err != nil {
		return nil
	}
	pk, _, _, _, err := ssh.ParseAuthorizedKey(raw)
	if err != nil {
		return nil
	}
	return pk
}

func collectOSLoginSigners(sagSigner, gceSigner ssh.Signer) []ssh.Signer {
	var out []ssh.Signer
	if sagSigner != nil {
		out = append(out, sagSigner)
	}
	if gceSigner != nil && (sagSigner == nil || !keysEqual(sagSigner.PublicKey(), gceSigner.PublicKey())) {
		out = append(out, gceSigner)
	}
	return out
}

func collectNonOSLoginSigners(sagPrivPath string, sagSigner, gceSigner ssh.Signer) []ssh.Signer {
	var out []ssh.Signer
	if gceSigner != nil {
		out = append(out, gceSigner)
	}
	if sagSigner != nil && (gceSigner == nil || !keysEqual(gceSigner.PublicKey(), sagSigner.PublicKey())) {
		out = append(out, sagSigner)
	}
	_ = sagPrivPath
	return out
}

// collectSSHAgentSigners dials SSH_AUTH_SOCK for the duration of one SSH
// handshake and returns its signers plus the connection closer so sockets are
// never leaked in cached metadata.
func collectSSHAgentSigners() ([]ssh.Signer, io.Closer) {
	sock := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK"))
	if sock == "" {
		return nil, nil
	}
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return nil, nil
	}
	ag := agent.NewClient(conn)
	signers, err := ag.Signers()
	if err != nil || len(signers) == 0 {
		_ = conn.Close()
		return nil, nil
	}
	return signers, conn
}

func sagittariusGCPKnownHostsPath() (string, error) {
	home, err := storage.EnsureGlobalHome()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, gceSSHKeyDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, gceKnownHostsName), nil
}

func checkKnownHostsFile(path, hostname string, remote net.Addr, key ssh.PublicKey) (matched bool, err error) {
	f, oErr := os.Open(path)
	if oErr != nil {
		if errors.Is(oErr, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("open known_hosts %s: %w", path, oErr)
	}
	info, statErr := f.Stat()
	_ = f.Close()
	if statErr != nil {
		return false, fmt.Errorf("stat known_hosts %s: %w", path, statErr)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("known_hosts %s is not a regular file", path)
	}
	if info.Size() == 0 {
		return false, nil
	}

	cb, err := knownhosts.New(path)
	if err != nil {
		return false, fmt.Errorf("parse known_hosts %s: %w", path, err)
	}
	verifyErr := cb(hostname, remote, key)
	if verifyErr == nil {
		return true, nil
	}
	if keyErr, ok := errors.AsType[*knownhosts.KeyError](verifyErr); ok {
		if len(keyErr.Want) == 0 {
			// Unknown host in this file; allow caller to fall through / TOFU.
			return false, nil
		}
		if _, isCert := key.(*ssh.Certificate); !isCert && allKnownKeysAreCertAuthority(path, keyErr.Want) {
			// Only @cert-authority lines matched this hostname while verifying a
			// plain host key; treat as unknown rather than a key mismatch.
			return false, nil
		}
	}
	return false, fmt.Errorf("SSH host key verification failed for %s (%s): %w", hostname, path, verifyErr)
}

func probeKnownHostKeyTypes(path, aliasAddr string) []string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil
	}
	cb, err := knownhosts.New(path)
	if err != nil {
		return nil
	}
	probeKey := staticProbeEd25519Key()
	verifyErr := cb(aliasAddr, iapAddr{label: aliasAddr}, probeKey)
	if verifyErr == nil {
		return []string{probeKey.Type()}
	}
	keyErr, ok := errors.AsType[*knownhosts.KeyError](verifyErr)
	if !ok || len(keyErr.Want) == 0 {
		return nil
	}
	var types []string
	for _, w := range keyErr.Want {
		if w.Key == nil {
			continue
		}
		filePath := w.Filename
		if filePath == "" {
			filePath = path
		}
		if isCertAuthorityKnownHostLine(filePath, w.Line) {
			continue
		}
		types = append(types, w.Key.Type())
	}
	return types
}

func allKnownKeysAreCertAuthority(defaultPath string, wants []knownhosts.KnownKey) bool {
	if len(wants) == 0 {
		return false
	}
	for _, w := range wants {
		filePath := w.Filename
		if filePath == "" {
			filePath = defaultPath
		}
		if !isCertAuthorityKnownHostLine(filePath, w.Line) {
			return false
		}
	}
	return true
}

func isCertAuthorityKnownHostLine(path string, lineNum int) bool {
	if lineNum <= 0 || strings.TrimSpace(path) == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() {
		// Read-only probe of known_hosts marker; close error does not alter result.
		_ = f.Close()
	}()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxKnownHostLineBytes)
	for cur := 1; sc.Scan(); cur++ {
		if cur != lineNum {
			continue
		}
		trimmed := strings.TrimLeft(sc.Text(), " \t")
		if !strings.HasPrefix(trimmed, "@cert-authority") {
			return false
		}
		rest := trimmed[len("@cert-authority"):]
		return len(rest) > 0 && (rest[0] == ' ' || rest[0] == '\t')
	}
	return false
}

func appendKnownHostLine(path, hostAlias string, key ssh.PublicKey) error {
	line := knownhosts.Line([]string{hostAlias}, key)
	// Avoid duplicating lines if a concurrent caller already wrote it.
	if existing, err := os.ReadFile(path); err == nil {
		sc := bufio.NewScanner(strings.NewReader(string(existing)))
		for sc.Scan() {
			if sc.Text() == line {
				return nil
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read known_hosts %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open known_hosts %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	if _, err := fmt.Fprintln(f, line); err != nil {
		return fmt.Errorf("write known_hosts %s: %w", path, err)
	}
	return nil
}

func keysEqual(a, b ssh.PublicKey) bool {
	if a == nil || b == nil {
		return false
	}
	return a.Type() == b.Type() && string(a.Marshal()) == string(b.Marshal())
}
