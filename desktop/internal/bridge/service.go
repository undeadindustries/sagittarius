// Package bridge implements the Wails-bound Protocol v2 client service for the
// Sagittarius desktop UI. It has zero Wails or cgo imports so its event,
// notification-gating, and approval-badge state machines can be unit-tested
// directly against in-memory JSON-RPC streams.
package bridge

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// Event names emitted from Go to the WebView frontend.
const (
	EventDaemonNotification = "sagittarius:event"
	EventLaunchHandOff      = "sagittarius:handoff"
	EventMenuAction         = "sagittarius:menu"
)

// LaunchFlags holds startup arguments passed by internal/launcher.LaunchDesktop
// or a direct CLI invocation of the desktop binary.
type LaunchFlags struct {
	SocketPath     string `json:"socketPath,omitempty"`
	SessionID      string `json:"sessionId,omitempty"`
	WorkDir        string `json:"workDir,omitempty"`
	SmokeBootstrap bool   `json:"-"`
}

// ParseLaunchFlags parses --socket, --session, and --cwd while ignoring macOS
// LaunchServices process-serial-number arguments (-psn_*).
func ParseLaunchFlags(args []string) LaunchFlags {
	filtered := make([]string, 0, len(args))
	for _, a := range args {
		if strings.HasPrefix(a, "-psn_") || strings.HasPrefix(a, "-NSDocumentRevisionsDebugMode") {
			continue
		}
		filtered = append(filtered, a)
	}

	var out LaunchFlags
	fs := flag.NewFlagSet("sagittarius-desktop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&out.SocketPath, "socket", "", "daemon Unix socket path")
	fs.StringVar(&out.SessionID, "session", "", "initial session ID to attach")
	fs.StringVar(&out.WorkDir, "cwd", "", "initial workspace root")
	fs.BoolVar(&out.SmokeBootstrap, "smoke-bootstrap", false, "verify daemon bootstrap/attach and exit")
	_ = fs.Parse(filtered)

	out.SocketPath = strings.TrimSpace(out.SocketPath)
	out.SessionID = strings.TrimSpace(out.SessionID)
	out.WorkDir = strings.TrimSpace(out.WorkDir)
	return out
}

// ToAdditionalData encodes f for Wails SingleInstanceOptions hand-off.
func (f LaunchFlags) ToAdditionalData() map[string]string {
	m := map[string]string{}
	if f.SocketPath != "" {
		m["socket"] = f.SocketPath
	}
	if f.SessionID != "" {
		m["session"] = f.SessionID
	}
	if f.WorkDir != "" {
		m["cwd"] = f.WorkDir
	}
	return m
}

// LaunchFlagsFromSecondInstance extracts LaunchFlags from Wails single-instance
// IPC data.
func LaunchFlagsFromSecondInstance(args []string, workingDir string, data map[string]string) LaunchFlags {
	parsed := ParseLaunchFlags(args)
	if v := strings.TrimSpace(data["socket"]); v != "" {
		parsed.SocketPath = v
	}
	if v := strings.TrimSpace(data["session"]); v != "" {
		parsed.SessionID = v
	}
	if v := strings.TrimSpace(data["cwd"]); v != "" {
		parsed.WorkDir = v
	}
	if parsed.WorkDir == "" {
		parsed.WorkDir = strings.TrimSpace(workingDir)
	}
	return parsed
}

// Host abstracts native OS window, dialog, clipboard, tray, and notification
// operations provided by the Wails shell.
type Host interface {
	EmitEvent(name string, data any)
	ShowAndFocusWindow()
	IsWindowFocused() bool
	PickDirectory(title, button string) (string, error)
	PickImageFiles() ([]string, error)
	SetClipboardText(text string) error
	RequestNotificationAuth() (bool, error)
	SendNotification(id, title, body, sessionID string)
	RemoveNotification(id string)
	UpdateTrayPending(count int)
}

// BootstrapResult returns the initial daemon handshake, project/session lists,
// and CLI hand-off flags when the frontend boots.
type BootstrapResult struct {
	Init          protocol.InitializeResult `json:"init"`
	Projects      []protocol.ProjectRef     `json:"projects"`
	Sessions      []protocol.SessionSummary `json:"sessions"`
	InitialLaunch LaunchFlags               `json:"initialLaunch"`
	ClientID      string                    `json:"clientId"`
}

// Service is the Wails-bound Go service (`github.com/undeadindustries/sagittarius/desktop/internal/bridge.Service`)
// exposing Protocol v2 daemon operations and native OS pickers to the frontend.
type Service struct {
	version  string
	clientID string

	mu          sync.Mutex
	launchFlags LaunchFlags
	socketPath  string
	cli         *client.Client
	initRes     *protocol.InitializeResult
	unsubEvents func()
	host        Host

	pendingMu        sync.Mutex
	pendingApprovals map[string]string // interactionId -> sessionId
}

// New constructs a Service seeded with initial CLI launch flags.
func New(launch LaunchFlags, version string) *Service {
	if strings.TrimSpace(version) == "" {
		version = "dev"
	}
	return &Service{
		version:          version,
		clientID:         fmt.Sprintf("desktop-%d", os.Getpid()),
		launchFlags:      launch,
		socketPath:       launch.SocketPath,
		pendingApprovals: make(map[string]string),
	}
}

// AttachHost wires the native OS Host implementation before Run().
func (s *Service) AttachHost(h Host) {
	s.mu.Lock()
	s.host = h
	s.mu.Unlock()
}

// AttachClientForTest injects a pre-connected Protocol v2 client for unit tests.
func (s *Service) AttachClientForTest(cli *client.Client, initRes protocol.InitializeResult) {
	s.mu.Lock()
	s.cli = cli
	cp := initRes
	s.initRes = &cp
	s.unsubEvents = cli.OnEvent(s.onDaemonEvent)
	s.mu.Unlock()
}

// Close closes the underlying daemon client connection cleanly on app exit.
func (s *Service) Close() error {
	s.mu.Lock()
	unsub := s.unsubEvents
	cli := s.cli
	s.unsubEvents = nil
	s.cli = nil
	s.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	if cli != nil {
		return cli.Close()
	}
	return nil
}

// HandleSecondInstance updates socket/launch state and notifies the frontend to
// open or focus the handed-off session.
func (s *Service) HandleSecondInstance(flags LaunchFlags) {
	s.mu.Lock()
	if flags.SocketPath != "" && flags.SocketPath != s.socketPath {
		if s.unsubEvents != nil {
			s.unsubEvents()
			s.unsubEvents = nil
		}
		if s.cli != nil {
			_ = s.cli.Close()
			s.cli = nil
		}
		s.socketPath = flags.SocketPath
	}
	s.launchFlags = flags
	host := s.host
	s.mu.Unlock()

	if host != nil {
		host.ShowAndFocusWindow()
		host.EmitEvent(EventLaunchHandOff, flags)
	}
}

func (s *Service) ensureClient(ctx context.Context) (*client.Client, *protocol.InitializeResult, error) {
	s.mu.Lock()
	existing := s.cli
	existingInit := s.initRes
	sockPath := s.socketPath
	s.mu.Unlock()

	if existing != nil && existingInit != nil {
		probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		_, err := existing.DaemonInfo(probeCtx)
		cancel()
		if err == nil {
			return existing, existingInit, nil
		}
		_ = s.Close()
	}

	cli, initRes, err := client.DialOrStartDaemon(ctx, client.DialOptions{
		SocketPath:    sockPath,
		ClientName:    "sagittarius-desktop",
		ClientVersion: s.version,
		AutoSpawn:     true,
		Timeout:       8 * time.Second,
	})
	if err != nil {
		return nil, nil, err
	}

	s.mu.Lock()
	if s.cli != nil {
		curCli, curInit := s.cli, s.initRes
		s.mu.Unlock()
		_ = cli.Close()
		return curCli, curInit, nil
	}
	s.cli = cli
	s.initRes = initRes
	s.unsubEvents = cli.OnEvent(s.onDaemonEvent)
	s.mu.Unlock()

	return cli, initRes, nil
}

func (s *Service) onDaemonEvent(ev protocol.Event) {
	switch ev.Type {
	case protocol.EventInteractionRequest:
		if ev.Interaction != nil && ev.Interaction.InteractionID != "" {
			s.recordPendingApproval(ev.Interaction.InteractionID, ev.SessionID)
			s.maybeNotifyInteraction(ev.SessionID, *ev.Interaction)
		}
	case protocol.EventInteractionResolved:
		if ev.InteractionID != "" {
			s.clearPendingApproval(ev.InteractionID)
		}
	case protocol.EventSessionClosed:
		if ev.SessionID != "" {
			s.clearSessionApprovals(ev.SessionID)
		}
	}

	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil {
		host.EmitEvent(EventDaemonNotification, ev)
	}
}

func (s *Service) recordPendingApproval(interactionID, sessionID string) {
	s.pendingMu.Lock()
	s.pendingApprovals[interactionID] = sessionID
	count := len(s.pendingApprovals)
	s.pendingMu.Unlock()

	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil {
		host.UpdateTrayPending(count)
	}
}

func (s *Service) clearPendingApproval(interactionID string) {
	s.pendingMu.Lock()
	delete(s.pendingApprovals, interactionID)
	count := len(s.pendingApprovals)
	s.pendingMu.Unlock()

	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil {
		host.RemoveNotification(interactionID)
		host.UpdateTrayPending(count)
	}
}

func (s *Service) clearSessionApprovals(sessionID string) {
	var removed []string
	s.pendingMu.Lock()
	for id, sid := range s.pendingApprovals {
		if sid == sessionID {
			removed = append(removed, id)
			delete(s.pendingApprovals, id)
		}
	}
	count := len(s.pendingApprovals)
	s.pendingMu.Unlock()

	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil {
		for _, id := range removed {
			host.RemoveNotification(id)
		}
		host.UpdateTrayPending(count)
	}
}

// PendingApprovalCount reports the number of unresolved approval/ask prompts
// across attached sessions.
func (s *Service) PendingApprovalCount() int {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	return len(s.pendingApprovals)
}

func (s *Service) maybeNotifyInteraction(sessionID string, p protocol.InteractionPayload) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil || host.IsWindowFocused() {
		return
	}

	title := "Tool approval needed"
	body := p.Text
	if p.Kind == protocol.InteractionAsk {
		title = "Sagittarius has a question"
		if p.Question != "" {
			body = p.Question
		}
	} else if p.ToolName != "" {
		title = fmt.Sprintf("Approve %s", p.ToolName)
	}
	if len(body) > 180 {
		body = body[:177] + "..."
	}
	host.SendNotification(p.InteractionID, title, body, sessionID)
}

// Bootstrap connects to (or starts) the local daemon and returns initial
// workspace and session metadata for the UI.
func (s *Service) Bootstrap(ctx context.Context) (*BootstrapResult, error) {
	cli, initRes, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	projRes, err := cli.ProjectList(ctx)
	if err != nil {
		return nil, err
	}
	sessRes, err := cli.SessionList(ctx, "", "")
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	launch := s.launchFlags
	s.launchFlags.SessionID = ""
	s.mu.Unlock()

	return &BootstrapResult{
		Init:          *initRes,
		Projects:      projRes.Projects,
		Sessions:      sessRes.Sessions,
		InitialLaunch: launch,
		ClientID:      s.clientID,
	}, nil
}

// PickProjectFolder opens the native OS directory chooser.
func (s *Service) PickProjectFolder() (string, error) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return "", errors.New("host UI not initialized")
	}
	return host.PickDirectory("Open Project Directory", "Open Project")
}

// PickPromptImages opens the native OS file chooser for image attachments,
// validates the 5 MiB per-image limit, and returns base64 ContentBlocks.
func (s *Service) PickPromptImages() ([]protocol.ContentBlock, error) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return nil, errors.New("host UI not initialized")
	}
	paths, err := host.PickImageFiles()
	if err != nil || len(paths) == 0 {
		return nil, nil
	}
	return ReadImageBlocks(paths)
}

// ReadImageBlocks loads image paths from disk, enforces the 5 MiB limit and
// MIME allowlist, and encodes them as base64 ContentBlocks.
func ReadImageBlocks(paths []string) ([]protocol.ContentBlock, error) {
	out := make([]protocol.ContentBlock, 0, len(paths))
	for _, p := range paths {
		raw, rErr := os.ReadFile(p)
		if rErr != nil {
			return nil, fmt.Errorf("read %s: %w", filepath.Base(p), rErr)
		}
		if len(raw) > protocol.DefaultMaxImageBytes {
			return nil, fmt.Errorf("%s exceeds the 5 MiB image limit", filepath.Base(p))
		}
		mimeType := detectImageMIME(p)
		if mimeType == "" {
			return nil, fmt.Errorf("unsupported image format for %s", filepath.Base(p))
		}
		out = append(out, protocol.ContentBlock{
			Type:     protocol.ContentImage,
			MIMEType: mimeType,
			Data:     base64.StdEncoding.EncodeToString(raw),
			Text:     filepath.Base(p),
		})
	}
	return out, nil
}

func detectImageMIME(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".png":
		return protocol.MIMEPNG
	case ".jpg", ".jpeg":
		return protocol.MIMEJPEG
	case ".webp":
		return protocol.MIMEWebP
	case ".gif":
		return protocol.MIMEGIF
	default:
		t := mime.TypeByExtension(ext)
		if strings.HasPrefix(t, "image/") {
			return t
		}
		return ""
	}
}

// CopyText copies text to the native OS clipboard.
func (s *Service) CopyText(text string) error {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return errors.New("host UI not initialized")
	}
	return host.SetClipboardText(text)
}

// RequestNotificationPermission requests OS notification permission once.
func (s *Service) RequestNotificationPermission() (bool, error) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return false, nil
	}
	return host.RequestNotificationAuth()
}

// --- Protocol v2 RPC passthroughs ---

func (s *Service) DaemonInfo(ctx context.Context) (*protocol.DaemonDescriptor, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.DaemonInfo(ctx)
}

func (s *Service) ProjectList(ctx context.Context) (*protocol.ProjectListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProjectList(ctx)
}

func (s *Service) ProjectOpen(ctx context.Context, root string) (*protocol.ProjectRef, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProjectOpen(ctx, root)
}

func (s *Service) ProjectCreate(ctx context.Context, path string, gitInit bool) (*protocol.ProjectRef, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProjectCreate(ctx, path, gitInit)
}

func (s *Service) SessionList(ctx context.Context, root, scope string) (*protocol.SessionListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SessionList(ctx, root, scope)
}

func (s *Service) SessionNew(ctx context.Context, p protocol.SessionNewParams) (*protocol.SessionHandle, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SessionNew(ctx, p)
}

func (s *Service) SessionResume(ctx context.Context, p protocol.SessionResumeParams) (*protocol.SessionHandle, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SessionResume(ctx, p)
}

func (s *Service) SessionAttach(ctx context.Context, sessionID string, afterSeq uint64) (*protocol.SessionAttachResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cli.SessionAttach(ctx, sessionID, afterSeq)
	if err != nil {
		return nil, err
	}
	for _, p := range res.Pending {
		if p.InteractionID != "" {
			s.recordPendingApproval(p.InteractionID, sessionID)
		}
	}
	return res, nil
}

func (s *Service) SessionDetach(ctx context.Context, sessionID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.SessionDetach(ctx, sessionID)
}

func (s *Service) SessionClose(ctx context.Context, sessionID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	s.clearSessionApprovals(sessionID)
	return cli.SessionClose(ctx, sessionID)
}

func (s *Service) SessionSnapshot(ctx context.Context, sessionID string) (*protocol.SessionSnapshotResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	snap, err := cli.SessionSnapshot(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	for _, p := range snap.Pending {
		if p.InteractionID != "" {
			s.recordPendingApproval(p.InteractionID, sessionID)
		}
	}
	return snap, nil
}

func (s *Service) SessionYolo(ctx context.Context, sessionID string) (*protocol.SessionYoloResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SessionYolo(ctx, sessionID)
}

func (s *Service) Prompt(ctx context.Context, sessionID string, content []protocol.ContentBlock) (string, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return "", err
	}
	return cli.Prompt(ctx, sessionID, content)
}

func (s *Service) Cancel(ctx context.Context, sessionID, turnID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.Cancel(ctx, sessionID, turnID)
}

func (s *Service) RespondInteraction(ctx context.Context, p protocol.InteractionRespondParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	if p.ClientID == "" {
		p.ClientID = s.clientID
	}
	err = cli.RespondInteraction(ctx, p)
	if p.InteractionID != "" {
		s.clearPendingApproval(p.InteractionID)
	}
	return err
}

func (s *Service) ShellInput(ctx context.Context, p protocol.ShellInputParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ShellInput(ctx, p)
}

func (s *Service) SubagentCancel(ctx context.Context, sessionID, toolCallID string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SubagentCancel(ctx, sessionID, toolCallID)
}

func (s *Service) OpsList(ctx context.Context, sessionID string) (*protocol.OpsListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.OpsList(ctx, sessionID)
}

func (s *Service) OpsInvoke(ctx context.Context, p protocol.OpsInvokeParams) (*protocol.OpsInvokeResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.OpsInvoke(ctx, p)
}

func (s *Service) Complete(ctx context.Context, p protocol.CompleteParams) (*protocol.CompleteResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.Complete(ctx, p)
}

func (s *Service) SettingsSchema(ctx context.Context) (*protocol.SettingsSchemaResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SettingsSchema(ctx)
}

func (s *Service) SettingsGet(ctx context.Context, scope, root string) (*protocol.SettingsGetResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SettingsGet(ctx, scope, root)
}

func (s *Service) SettingsSet(ctx context.Context, p protocol.SettingsSetParams) (*protocol.SettingsWriteResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SettingsSet(ctx, p)
}

func (s *Service) SettingsClear(ctx context.Context, p protocol.SettingsClearParams) (*protocol.SettingsWriteResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.SettingsClear(ctx, p)
}

func (s *Service) ProvidersList(ctx context.Context, sessionID string) (*protocol.ProvidersListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersList(ctx, sessionID)
}

func (s *Service) ProvidersSwitch(ctx context.Context, p protocol.ProvidersSwitchParams) (*protocol.StatusSnapshot, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersSwitch(ctx, p)
}

func (s *Service) ProvidersSaveCustom(ctx context.Context, p protocol.ProvidersSaveCustomParams) (*protocol.ProvidersSaveCustomResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersSaveCustom(ctx, p)
}

func (s *Service) ProvidersRemoveCustom(ctx context.Context, sessionID, providerID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ProvidersRemoveCustom(ctx, sessionID, providerID)
}

func (s *Service) ProvidersSecret(ctx context.Context, p protocol.ProvidersSecretParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersSecret(ctx, p)
}

func (s *Service) ProvidersSetting(ctx context.Context, p protocol.ProvidersSettingParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersSetting(ctx, p)
}

func (s *Service) ProvidersDiscover(ctx context.Context, sessionID, providerID string) (*protocol.ProvidersDiscoverResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersDiscover(ctx, sessionID, providerID)
}

func (s *Service) ProvidersCurate(ctx context.Context, p protocol.ProvidersCurateParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ProvidersCurate(ctx, p)
}

func (s *Service) ProvidersTest(ctx context.Context, sessionID, providerID string) (*protocol.ProvidersTestResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ProvidersTest(ctx, sessionID, providerID)
}

func (s *Service) OnboardingPrepare(ctx context.Context, p protocol.OnboardingPrepareParams) (*protocol.OnboardingPrepareResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.OnboardingPrepare(ctx, p)
}

func (s *Service) OnboardingComplete(ctx context.Context, p protocol.OnboardingCompleteParams) (*protocol.SessionHandle, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.OnboardingComplete(ctx, p)
}

func (s *Service) ModelsList(ctx context.Context, sessionID string) (*protocol.ModelsListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ModelsList(ctx, sessionID)
}

func (s *Service) ModelsSelect(ctx context.Context, p protocol.ModelsSelectParams) (*protocol.ModelsSelectResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ModelsSelect(ctx, p)
}

func (s *Service) ModelsSetting(ctx context.Context, p protocol.ModelsSettingParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ModelsSetting(ctx, p)
}

func (s *Service) ReasoningCycle(ctx context.Context, sessionID string) (*protocol.ReasoningCycleResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ReasoningCycle(ctx, sessionID)
}

func (s *Service) ModesGet(ctx context.Context, sessionID string) (*protocol.ModesGetResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ModesGet(ctx, sessionID)
}

func (s *Service) ModesSet(ctx context.Context, p protocol.ModesSetParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ModesSet(ctx, p)
}

func (s *Service) MCPList(ctx context.Context, sessionID string) (*protocol.MCPListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.MCPList(ctx, sessionID)
}

func (s *Service) MCPSave(ctx context.Context, p protocol.MCPSaveParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.MCPSave(ctx, p)
}

func (s *Service) MCPRemove(ctx context.Context, sessionID, name string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.MCPRemove(ctx, sessionID, name)
}

func (s *Service) MCPToggle(ctx context.Context, p protocol.MCPToggleParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.MCPToggle(ctx, p)
}

func (s *Service) MCPReload(ctx context.Context, sessionID string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.MCPReload(ctx, sessionID)
}

func (s *Service) ToolsList(ctx context.Context, sessionID string) (*protocol.ToolsListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.ToolsList(ctx, sessionID)
}

func (s *Service) ToolsToggle(ctx context.Context, p protocol.ToolsToggleParams) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ToolsToggle(ctx, p)
}

func (s *Service) ToolsReload(ctx context.Context, sessionID string) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.ToolsReload(ctx, sessionID)
}

func (s *Service) PromptsList(ctx context.Context, sessionID string) (*protocol.PromptsListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PromptsList(ctx, sessionID)
}

func (s *Service) PromptsGet(ctx context.Context, sessionID, name string) (*protocol.PromptsGetResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PromptsGet(ctx, sessionID, name)
}

func (s *Service) PromptsSelect(ctx context.Context, p protocol.PromptsSelectParams) (*protocol.PromptsSelectResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PromptsSelect(ctx, p)
}

func (s *Service) PromptsSave(ctx context.Context, p protocol.PromptsSaveParams) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PromptsSave(ctx, p)
}

func (s *Service) PromptsDelete(ctx context.Context, sessionID, name string) (*protocol.OKResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.PromptsDelete(ctx, sessionID, name)
}

func (s *Service) BgProcList(ctx context.Context, sessionID string) (*protocol.BgProcListResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.BgProcList(ctx, sessionID)
}

func (s *Service) BgProcOutput(ctx context.Context, sessionID string, pid int) (*protocol.BgProcOutputResult, error) {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return nil, err
	}
	return cli.BgProcOutput(ctx, sessionID, pid)
}

func (s *Service) BgProcKill(ctx context.Context, sessionID string, pid int) error {
	cli, _, err := s.ensureClient(ctx)
	if err != nil {
		return err
	}
	return cli.BgProcKill(ctx, sessionID, pid)
}
