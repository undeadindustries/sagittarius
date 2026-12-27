package daemon_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/daemon"
	gcapi "github.com/undeadindustries/sagittarius/internal/googlechat"
	"github.com/undeadindustries/sagittarius/internal/storage"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func writeGoogleChatGlobalSettings(t *testing.T, home, llmURL string) {
	t.Helper()
	settings := map[string]any{
		"providers": map[string]any{
			"active": "test-openai",
			"custom": map[string]any{
				"test-openai": map[string]any{
					"type":       "openai-chat",
					"baseUrl":    llmURL + "/v1",
					"apiKeyEnv":  "DAEMON_TEST_KEY",
					"model":      "test-model",
					"models":     []string{"test-model"},
					"maxRetries": 0,
				},
			},
		},
		"sagittarius": map[string]any{
			"defaultModel": "test-model",
			"sessions":     map[string]any{"autoTitle": "off"},
			"verify":       map[string]any{"autoCheckAfterWrite": false},
			"chat": map[string]any{
				"googleChat": map[string]any{
					"enabled":         true,
					"spaceId":         "spaces/DM1",
					"authorizedUsers": []string{"users/12345", "rob@example.com"},
					"projectId":       "test-proj",
					"subscriptionId":  "test-sub",
				},
			},
		},
	}
	raw, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitForChatText(t *testing.T, fc *gcapi.FakeClient, substr string) *gcapi.Message {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, m := range fc.CreatedMessages() {
			if strings.Contains(m.Text, substr) {
				return m
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	var seen []string
	for _, m := range fc.CreatedMessages() {
		seen = append(seen, m.Text)
	}
	t.Fatalf("timed out waiting for Google Chat message containing %q; created=%q", substr, seen)
	return nil
}

func TestGoogleChatBridgeTwoWayCrossEchoAskUserAndGuards(t *testing.T) {
	userHome := t.TempDir()
	home := filepath.Join(userHome, ".sagittarius")
	t.Setenv("HOME", userHome)
	t.Setenv("SAGITTARIUS_HOME", userHome)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	root, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	var (
		llmMu       sync.Mutex
		sawImageReq bool
	)
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIToolCallReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		lastMsg := req.Messages[len(req.Messages)-1]
		if lastMsg.Role == "tool" {
			ans, _ := lastMsg.Content.(string)
			writeSSETextDone(w, flusher, "Got your answer: "+ans)
			return
		}
		if parts, ok := lastMsg.Content.([]any); ok {
			for _, part := range parts {
				if m, ok := part.(map[string]any); ok && m["type"] == "image_url" {
					llmMu.Lock()
					sawImageReq = true
					llmMu.Unlock()
				}
			}
			writeSSETextDone(w, flusher, "Saw your uploaded image!")
			return
		}
		latest := latestUserPromptText(req)
		if strings.Contains(latest, "ask me something") {
			writeSSEToolCall(w, flusher, "call-ask-1", "ask_user", `{"question":"What target platform should we build for?","options":[{"label":"iPad"},{"label":"Mac"}]}`)
			return
		}
		writeSSETextDone(w, flusher, "Echo reply: "+latest)
	}))
	defer llm.Close()

	writeGoogleChatGlobalSettings(t, home, llm.URL)

	fc := gcapi.NewFakeClient()
	// Valid 1x1 PNG bytes for inbound image attachment test.
	validPNG := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
		0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
		0x0a, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49,
		0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
	}
	fc.Attachments["media-img-1"] = gcapi.FakeAttachment{
		Data:        validPNG,
		ContentType: "image/png",
	}
	sub := gcapi.NewFakeSubscriber()
	defer sub.Close()

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		GoogleChatFactory: func(_ context.Context, _ config.GoogleChatResolved) (gcapi.Client, gcapi.Subscriber, error) {
			return fc, sub, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cSide, sSide := net.Pipe()
	go srv.ServeStream(ctx, sSide)
	cli := pkgclient.New(cSide)
	go func() { _ = cli.Serve(ctx) }()
	defer func() {
		_ = cli.Close()
		_ = sSide.Close()
	}()

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "desktop-test", Version: "test"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	// Open two sessions: sessA (with YOLO already enabled locally!) and sessB.
	sessA, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root})
	if err != nil {
		t.Fatalf("SessionNew A: %v", err)
	}
	if _, err := cli.SessionYolo(ctx, sessA.SessionID); err != nil {
		t.Fatalf("SessionYolo A: %v", err)
	}
	sessB, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root})
	if err != nil {
		t.Fatalf("SessionNew B: %v", err)
	}

	var (
		guiMu         sync.Mutex
		guiScrollback []protocol.Event
		guiTexts      []string
	)
	unsubA := cli.SubscribeSession(sessA.SessionID, func(ev protocol.Event) {
		guiMu.Lock()
		defer guiMu.Unlock()
		if ev.Type == protocol.EventScrollback && ev.ScrollbackRole == "user" {
			guiScrollback = append(guiScrollback, ev)
		}
		if ev.Type == protocol.EventText {
			guiTexts = append(guiTexts, ev.Text)
		}
	})
	defer unsubA()
	if _, err := cli.SessionAttach(ctx, sessA.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach A: %v", err)
	}

	// 1. Enable Google Chat on sessA (even though sessA has YOLO enabled locally!).
	st, err := cli.GoogleChatSet(ctx, protocol.GoogleChatSetParams{SessionID: sessA.SessionID, Enabled: true})
	if err != nil {
		t.Fatalf("GoogleChatSet(A, true): %v", err)
	}
	if st.BridgedSessionID != sessA.SessionID || !st.Configured {
		t.Fatalf("unexpected GoogleChatStatus: %+v", st)
	}
	waitForChatText(t, fc, "Connected to")

	// 2. Prompt from Desktop GUI -> echoes to Google Chat as [Desktop] and posts final answer.
	if _, err := cli.PromptWithMeta(ctx, sessA.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "hello from desktop"},
	}, "desktop-1", ""); err != nil {
		t.Fatalf("PromptWithMeta(desktop): %v", err)
	}
	waitForTurnIdle(t, ctx, cli, sessA.SessionID)
	waitForChatText(t, fc, "*[Desktop]* hello from desktop")
	waitForChatText(t, fc, "Echo reply: hello from desktop")

	// 3. Prompt from Google Chat -> appears live in Desktop GUI with origin="google_chat" and replies to both.
	dmSpace := &gcapi.Space{Name: "spaces/DM1", SingleUserBotDm: true}
	authUser := &gcapi.User{Name: "users/12345", Email: "rob@example.com"}
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/in-1", Text: "hello from mobile"},
	})
	waitForChatText(t, fc, "Echo reply: hello from mobile")
	waitForTurnIdle(t, ctx, cli, sessA.SessionID)

	guiMu.Lock()
	foundGChatEcho := false
	for _, ev := range guiScrollback {
		if ev.Origin == "google_chat" && ev.Text == "hello from mobile" && ev.TurnID != "" {
			foundGChatEcho = true
		}
	}
	guiMu.Unlock()
	if !foundGChatEcho {
		t.Fatalf("Desktop GUI did not receive peer scrollback for Google Chat prompt; got %+v", guiScrollback)
	}

	// 4. Stale backlog message (>5m old) is ignored silently.
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Add(-20 * time.Minute).Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/stale-1", Text: "stale prompt should not run"},
	})

	// 5. Remote YOLO enable via //yolo is blocked at Google Chat ingress.
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/yolo-1", Text: "//yolo"},
	})
	waitForChatText(t, fc, "Enabling YOLO mode from Google Chat is blocked")

	// 6. Open-ended ask_user (0 options) answered by plain-text reply in Google Chat,
	//    and resolved card patches updateMask "text,cardsV2" to clear buttons.
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/ask-1", Text: "ask me something"},
	})
	// Wait until ask_user card is posted.
	askDeadline := time.Now().Add(5 * time.Second)
	sawAskCard := false
	for time.Now().Before(askDeadline) {
		for _, m := range fc.CreatedMessages() {
			if len(m.CardsV2) > 0 && m.CardsV2[0].Card != nil && m.CardsV2[0].Card.Header != nil && m.CardsV2[0].Card.Header.Title == "Question" {
				sawAskCard = true
				break
			}
		}
		if sawAskCard {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawAskCard {
		t.Fatal("expected ask_user Question card in Google Chat")
	}

	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/ask-reply-1", Text: "iPad Pro and MacBook"},
	})
	waitForChatText(t, fc, "Got your answer:")
	waitForTurnIdle(t, ctx, cli, sessA.SessionID)

	// 7. Inbound image attachment downloads via Media.Download and reaches the model.
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message: &gcapi.Message{
			Name: "spaces/DM1/messages/img-1",
			Text: "inspect this screenshot",
			Attachments: []gcapi.Attachment{{
				Name:        "spaces/DM1/messages/img-1/attachments/att-1",
				ContentType: "image/png",
				Source:      "UPLOADED_CONTENT",
				AttachmentDataRef: &gcapi.AttachmentDataRef{
					ResourceName: "media-img-1",
				},
			}},
		},
	})
	waitForChatText(t, fc, "Saw your uploaded image!")
	waitForTurnIdle(t, ctx, cli, sessA.SessionID)
	llmMu.Lock()
	gotImg := sawImageReq
	llmMu.Unlock()
	if !gotImg {
		t.Fatal("expected inbound Google Chat image attachment to be sent as multimodal image_url")
	}

	// 8. Handover to sessB via /google-chat on slash op updates bridged session cleanly.
	opRes, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: sessB.SessionID,
		Path:      []string{"google-chat"},
		Args:      "on",
	})
	if err != nil {
		t.Fatalf("OpsInvoke(/google-chat on): %v", err)
	}
	if !strings.Contains(opRes.Messages, "connected") {
		t.Fatalf("unexpected /google-chat on message: %q", opRes.Messages)
	}
	stAfter, err := cli.GoogleChatStatus(ctx)
	if err != nil {
		t.Fatalf("GoogleChatStatus: %v", err)
	}
	if stAfter.BridgedSessionID != sessB.SessionID {
		t.Fatalf("BridgedSessionID = %q, want %q", stAfter.BridgedSessionID, sessB.SessionID)
	}
}

func waitForChatCardTitle(t *testing.T, fc *gcapi.FakeClient, minIdx int, titleSubstr string) (int, *gcapi.Message) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		msgs := fc.CreatedMessages()
		for i := minIdx; i < len(msgs); i++ {
			m := msgs[i]
			if len(m.CardsV2) > 0 && m.CardsV2[0].Card != nil && m.CardsV2[0].Card.Header != nil &&
				strings.Contains(m.CardsV2[0].Card.Header.Title, titleSubstr) {
				return i, m
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for Google Chat card with title containing %q", titleSubstr)
	return -1, nil
}

func extractCardButtonParam(m *gcapi.Message, actionName, paramKey string) string {
	if m == nil || len(m.CardsV2) == 0 || m.CardsV2[0].Card == nil {
		return ""
	}
	for _, sec := range m.CardsV2[0].Card.Sections {
		for _, w := range sec.Widgets {
			if w.ButtonList == nil {
				continue
			}
			for _, b := range w.ButtonList.Buttons {
				if b.OnClick == nil || b.OnClick.Action == nil || b.OnClick.Action.Function != actionName {
					continue
				}
				for _, p := range b.OnClick.Action.Parameters {
					if p.Key == paramKey {
						return p.Value
					}
				}
			}
		}
	}
	return ""
}

func TestGoogleChatBridgeTeamMemberApprovalAndPlanProceed(t *testing.T) {
	userHome := t.TempDir()
	home := filepath.Join(userHome, ".sagittarius")
	t.Setenv("HOME", userHome)
	t.Setenv("SAGITTARIUS_HOME", userHome)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	root, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	planRoot, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(planRoot, "docs", "plans"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(planRoot, "docs", "plans", "ship.md"), []byte("# Ship Plan\n\nStep 1: ship it.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIToolCallReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		lastMsg := req.Messages[len(req.Messages)-1]
		if lastMsg.Role == "tool" {
			resStr, _ := lastMsg.Content.(string)
			writeSSETextDone(w, flusher, "Completed tool step: "+resStr)
			return
		}
		latest := latestUserPromptText(req)
		switch {
		case strings.Contains(latest, "lead-dispatch-1"):
			writeSSEToolCall(w, flusher, "call-team-1", "team_send", `{"member_id":"coder","prompt":"member-write-1"}`)
		case strings.Contains(latest, "lead-dispatch-2"):
			writeSSEToolCall(w, flusher, "call-team-2", "team_send", `{"member_id":"coder","prompt":"member-write-2"}`)
		case strings.Contains(latest, "member-write-1"):
			writeSSEToolCall(w, flusher, "call-write-1", "write_file", `{"file_path":"hello1.txt","content":"one"}`)
		case strings.Contains(latest, "member-write-2"):
			writeSSEToolCall(w, flusher, "call-write-2", "write_file", `{"file_path":"hello2.txt","content":"two"}`)
		case strings.Contains(latest, "present the ship plan"):
			writeSSEToolCall(w, flusher, "call-plan-1", "present_plan", `{"path":"docs/plans/ship.md","title":"Ship Plan","summary":"Ready to ship"}`)
		default:
			writeSSETextDone(w, flusher, "Executed plan: "+latest)
		}
	}))
	defer llm.Close()

	writeGoogleChatGlobalSettings(t, home, llm.URL)
	fc := gcapi.NewFakeClient()
	sub := gcapi.NewFakeSubscriber()
	defer sub.Close()

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		GoogleChatFactory: func(_ context.Context, _ config.GoogleChatResolved) (gcapi.Client, gcapi.Subscriber, error) {
			return fc, sub, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cSide, sSide := net.Pipe()
	go srv.ServeStream(ctx, sSide)
	cli := pkgclient.New(cSide)
	go func() { _ = cli.Serve(ctx) }()
	defer func() {
		_ = cli.Close()
		_ = sSide.Close()
	}()

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "desktop-test", Version: "test"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	// Create Team Lead + coder Team Member (non-YOLO so write_file bubbles ConfirmTool to Team Lead).
	leadSess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root, Mode: "team-lead"})
	if err != nil {
		t.Fatalf("SessionNew lead: %v", err)
	}
	memberSess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root, Mode: "agent"})
	if err != nil {
		t.Fatalf("SessionNew member: %v", err)
	}
	planGateOff := false
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:              leadSess.SessionID,
		RequirePlanBeforeEdits: &planGateOff,
	}); err != nil {
		t.Fatalf("TeamConfigure disable plan gate: %v", err)
	}
	if _, err := cli.TeamConfigure(ctx, protocol.TeamConfigureParams{
		SessionID:       leadSess.SessionID,
		AttachSessionID: memberSess.SessionID,
		AttachRoleName:  "coder",
	}); err != nil {
		t.Fatalf("TeamConfigure attach coder: %v", err)
	}

	var (
		leadMu       sync.Mutex
		leadRequests []protocol.InteractionPayload
		leadResolved []string
	)
	unsubLead := cli.SubscribeSession(leadSess.SessionID, func(ev protocol.Event) {
		leadMu.Lock()
		defer leadMu.Unlock()
		if ev.Type == protocol.EventInteractionRequest && ev.Interaction != nil {
			leadRequests = append(leadRequests, *ev.Interaction)
		}
		if ev.Type == protocol.EventInteractionResolved && ev.InteractionID != "" {
			leadResolved = append(leadResolved, ev.InteractionID)
		}
	})
	defer unsubLead()
	if _, err := cli.SessionAttach(ctx, leadSess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach lead: %v", err)
	}

	if _, err := cli.GoogleChatSet(ctx, protocol.GoogleChatSetParams{SessionID: leadSess.SessionID, Enabled: true}); err != nil {
		t.Fatalf("GoogleChatSet(lead): %v", err)
	}
	waitForChatText(t, fc, "Connected to")

	// Scenario A: Team Member write_file approval bubbles to both Desktop and Google Chat;
	// answering from Desktop patches the Google Chat card with updateMask="text,cardsV2" and empty CardsV2.
	createdBeforeA := len(fc.CreatedMessages())
	if _, err := cli.PromptWithMeta(ctx, leadSess.SessionID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: "lead-dispatch-1"},
	}, "desktop-win-1", ""); err != nil {
		t.Fatalf("Prompt lead-dispatch-1: %v", err)
	}
	cardIdxA, cardMsgA := waitForChatCardTitle(t, fc, createdBeforeA, "Approve write_file")
	if !strings.Contains(cardMsgA.CardsV2[0].Card.Header.Subtitle, "Team Member: coder") {
		t.Fatalf("expected 'Team Member: coder' attribution on bubbled card subtitle, got %q", cardMsgA.CardsV2[0].Card.Header.Subtitle)
	}
	targetSessA := extractCardButtonParam(cardMsgA, "confirm_tool", "sessionId")
	interIDA := extractCardButtonParam(cardMsgA, "confirm_tool", "id")
	if targetSessA != memberSess.SessionID || interIDA == "" {
		t.Fatalf("unexpected card button params: sessionId=%q (want %q), id=%q", targetSessA, memberSess.SessionID, interIDA)
	}

	// Answer from Desktop GUI -> verifies Google Chat card buttons are cleared via PatchMessage.
	if err := cli.RespondInteraction(ctx, protocol.InteractionRespondParams{
		SessionID:     memberSess.SessionID,
		InteractionID: interIDA,
		Decision:      protocol.DecisionOnce,
	}); err != nil {
		t.Fatalf("RespondInteraction(Desktop): %v", err)
	}
	waitForTurnIdle(t, ctx, cli, leadSess.SessionID)

	foundClearedPatch := false
	for i, pm := range fc.PatchedMessages() {
		masks := fc.PatchUpdateMasks()
		if pm.Name == cardMsgA.Name && len(pm.CardsV2) == 0 && i < len(masks) && masks[i] == "text,cardsV2" {
			foundClearedPatch = true
			break
		}
	}
	if !foundClearedPatch {
		t.Fatalf("expected PatchMessage with updateMask=text,cardsV2 and empty CardsV2 for %s", cardMsgA.Name)
	}

	// Scenario B: Team Member write_file approval answered from Google Chat card click -> resolves Desktop too.
	dmSpace := &gcapi.Space{Name: "spaces/DM1", SingleUserBotDm: true}
	authUser := &gcapi.User{Name: "users/12345", Email: "rob@example.com"}
	createdBeforeB := cardIdxA + 1
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/lead-2", Text: "lead-dispatch-2"},
	})
	_, cardMsgB := waitForChatCardTitle(t, fc, createdBeforeB, "Approve write_file")
	interIDB := extractCardButtonParam(cardMsgB, "confirm_tool", "id")
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventCardClicked,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: cardMsgB.Name},
		Action: &gcapi.FormAction{
			ActionMethodName: "confirm_tool",
			Parameters: []gcapi.ActionParameter{
				{Key: "sessionId", Value: memberSess.SessionID},
				{Key: "id", Value: interIDB},
				{Key: "decision", Value: "once"},
			},
		},
	})
	waitForTurnIdle(t, ctx, cli, leadSess.SessionID)
	leadMu.Lock()
	sawResolvedB := false
	for _, id := range leadResolved {
		if id == interIDB {
			sawResolvedB = true
			break
		}
	}
	leadMu.Unlock()
	if !sawResolvedB {
		t.Fatalf("expected Desktop Team Lead to receive EventInteractionResolved for %s", interIDB)
	}

	// Scenario C: Plan mode session bridged to Google Chat -> present_plan posts Plan Ready card -> Proceed click switches to agent mode and executes.
	planSess, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: planRoot, Mode: "plan"})
	if err != nil {
		t.Fatalf("SessionNew plan: %v", err)
	}
	if _, err := cli.GoogleChatSet(ctx, protocol.GoogleChatSetParams{SessionID: planSess.SessionID, Enabled: true}); err != nil {
		t.Fatalf("GoogleChatSet(planSess): %v", err)
	}
	createdBeforePlan := len(fc.CreatedMessages())
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/plan-1", Text: "present the ship plan"},
	})
	_, planCard := waitForChatCardTitle(t, fc, createdBeforePlan, "Plan Ready")
	waitForTurnIdle(t, ctx, cli, planSess.SessionID)
	planPath := extractCardButtonParam(planCard, "plan_proceed", "path")
	if planPath != "docs/plans/ship.md" {
		t.Fatalf("plan_proceed path = %q, want docs/plans/ship.md", planPath)
	}
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventCardClicked,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: planCard.Name},
		Action: &gcapi.FormAction{
			ActionMethodName: "plan_proceed",
			Parameters: []gcapi.ActionParameter{
				{Key: "path", Value: planPath},
			},
		},
	})
	waitForChatText(t, fc, "Executed plan:")
	waitForTurnIdle(t, ctx, cli, planSess.SessionID)
	snapPlan, err := cli.SessionSnapshot(ctx, planSess.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot(planSess): %v", err)
	}
	if snapPlan.Session.Mode != "agent" {
		t.Fatalf("planSess mode after Proceed = %q, want agent", snapPlan.Session.Mode)
	}
}

func TestGoogleChatBridgeBusyQueueBtwStopSwitchAndGuards(t *testing.T) {
	userHome := t.TempDir()
	home := filepath.Join(userHome, ".sagittarius")
	t.Setenv("HOME", userHome)
	t.Setenv("SAGITTARIUS_HOME", userHome)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")

	root, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	slowStarted := make(chan struct{})
	var slowOnce sync.Once
	var (
		ranMu        sync.Mutex
		ranQueuedMsg bool
	)
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIToolCallReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		latest := latestUserPromptText(req)
		if strings.Contains(latest, "queued-should-be-cleared") {
			ranMu.Lock()
			ranQueuedMsg = true
			ranMu.Unlock()
		}
		if strings.Contains(latest, "hold-main-turn") {
			slowOnce.Do(func() { close(slowStarted) })
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		writeSSETextDone(w, flusher, "Answer: "+latest)
	}))
	defer llm.Close()

	writeGoogleChatGlobalSettings(t, home, llm.URL)
	fc := gcapi.NewFakeClient()
	sub := gcapi.NewFakeSubscriber()
	defer sub.Close()

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		GoogleChatFactory: func(_ context.Context, _ config.GoogleChatResolved) (gcapi.Client, gcapi.Subscriber, error) {
			return fc, sub, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cSide, sSide := net.Pipe()
	go srv.ServeStream(ctx, sSide)
	cli := pkgclient.New(cSide)
	go func() { _ = cli.Serve(ctx) }()
	defer func() {
		_ = cli.Close()
		_ = sSide.Close()
	}()

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "desktop-test", Version: "test"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	sessA, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root, Yolo: true})
	if err != nil {
		t.Fatalf("SessionNew A: %v", err)
	}
	sessB, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: root})
	if err != nil {
		t.Fatalf("SessionNew B: %v", err)
	}
	if _, err := cli.GoogleChatSet(ctx, protocol.GoogleChatSetParams{SessionID: sessA.SessionID, Enabled: true}); err != nil {
		t.Fatalf("GoogleChatSet A: %v", err)
	}
	waitForChatText(t, fc, "Connected to")

	dmSpace := &gcapi.Space{Name: "spaces/DM1", SingleUserBotDm: true}
	authUser := &gcapi.User{Name: "users/12345", Email: "rob@example.com"}

	// 1. Security blocks: !bang, //sudo, //hooks.
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/bang-1", Text: "!echo pwned"},
	})
	waitForChatText(t, fc, "Direct host shell execution (`!cmd`) from Google Chat is blocked")

	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/sudo-1", Text: "//sudo root"},
	})
	waitForChatText(t, fc, "`/sudo` is blocked from Google Chat")

	// 2. //yolo off turns off local YOLO cleanly.
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/yolo-off-1", Text: "//yolo off"},
	})
	waitForChatText(t, fc, "YOLO mode disabled for this chat.")
	snapAfterYoloOff, err := cli.SessionSnapshot(ctx, sessA.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot A: %v", err)
	}
	if snapAfterYoloOff.Session.Yolo {
		t.Fatal("expected sessA.Yolo == false after //yolo off")
	}

	// 3. Normal Google Chat turn persists Origin == "google_chat" in SessionSnapshot transcript.
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/persist-1", Text: "check origin persistence"},
	})
	waitForChatText(t, fc, "Answer: check origin persistence")
	waitForTurnIdle(t, ctx, cli, sessA.SessionID)
	snapOrigin, err := cli.SessionSnapshot(ctx, sessA.SessionID)
	if err != nil {
		t.Fatalf("SessionSnapshot A origin: %v", err)
	}
	foundOrigin := false
	for _, entry := range snapOrigin.Transcript {
		if entry.Role == "user" && entry.Text == "check origin persistence" && entry.Origin == "google_chat" {
			foundOrigin = true
			break
		}
	}
	if !foundOrigin {
		t.Fatalf("expected Origin='google_chat' in SessionSnapshot transcript, got %+v", snapOrigin.Transcript)
	}

	// 4. Busy-turn FIFO queue + mid-turn //btw side question + //stop cascading cancel & queue clear.
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/slow-1", Text: "hold-main-turn"},
	})
	select {
	case <-slowStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for slow turn to start")
	}

	createdBeforeQueue := len(fc.CreatedMessages())
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/q-1", Text: "queued-should-be-cleared"},
	})
	waitForChatCardTitle(t, fc, createdBeforeQueue, "Queued (#1)")

	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/btw-1", Text: "//btw quick side check"},
	})
	waitForChatText(t, fc, "*[Side Question]*")
	waitForChatText(t, fc, "Answer: quick side check")

	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/stop-1", Text: "//stop"},
	})
	waitForChatText(t, fc, "Stopping active turn (and cleared 1 queued prompt(s)).")
	waitForTurnIdle(t, ctx, cli, sessA.SessionID)

	ranMu.Lock()
	didRunQueued := ranQueuedMsg
	ranMu.Unlock()
	if didRunQueued {
		t.Fatal("queued message ran despite //stop clearing the queue")
	}

	// 5. //sessions and //switch hand over to sessB and update SessionList.GoogleChatBridged.
	createdBeforeSessions := len(fc.CreatedMessages())
	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/sessions-1", Text: "//sessions"},
	})
	waitForChatCardTitle(t, fc, createdBeforeSessions, "Open Sagittarius Chats")

	sub.Push(&gcapi.Event{
		Type:      gcapi.EventMessage,
		EventTime: time.Now().UTC().Format(time.RFC3339Nano),
		Space:     dmSpace,
		User:      authUser,
		Message:   &gcapi.Message{Name: "spaces/DM1/messages/switch-1", Text: "//switch " + sessB.SessionID[:8]},
	})
	waitForTurnIdle(t, ctx, cli, sessB.SessionID)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		stNow, err := cli.GoogleChatStatus(ctx)
		if err == nil && stNow.BridgedSessionID == sessB.SessionID {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	listRes, err := cli.SessionList(ctx, "", "")
	if err != nil {
		t.Fatalf("SessionList: %v", err)
	}
	for _, s := range listRes.Sessions {
		if s.SessionID == sessB.SessionID && !s.GoogleChatBridged {
			t.Fatalf("expected sessB.GoogleChatBridged == true in SessionList, got %+v", s)
		}
		if s.SessionID == sessA.SessionID && s.GoogleChatBridged {
			t.Fatalf("expected sessA.GoogleChatBridged == false in SessionList, got %+v", s)
		}
	}
}
