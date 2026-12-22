package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
)

type streamAssistRequest struct {
	Session        string                      `json:"session,omitempty"`
	Query          streamAssistQuery           `json:"query"`
	FileIDs        []string                    `json:"fileIds,omitempty"`
	ToolsSpec      *streamAssistToolsSpec      `json:"toolsSpec,omitempty"`
	GenerationSpec *streamAssistGenerationSpec `json:"generationSpec,omitempty"`
}

type streamAssistToolsSpec struct {
	WebGroundingSpec   *streamAssistWebGroundingSpec   `json:"webGroundingSpec,omitempty"`
	VertexAISearchSpec *streamAssistVertexAISearchSpec `json:"vertexAiSearchSpec,omitempty"`
}

type streamAssistWebGroundingSpec struct{}

type streamAssistVertexAISearchSpec struct {
	DataStoreSpecs []streamAssistDataStoreSpec `json:"dataStoreSpecs,omitempty"`
}

type streamAssistDataStoreSpec struct {
	DataStore string `json:"dataStore"`
}

type addContextFileRequest struct {
	FileName     string `json:"fileName"`
	MimeType     string `json:"mimeType,omitempty"`
	FileContents string `json:"fileContents"`
}

type addContextFileResponse struct {
	Session string `json:"session,omitempty"`
	FileID  string `json:"fileId,omitempty"`
}

type streamAssistQuery struct {
	Text string `json:"text"`
}

type streamAssistGenerationSpec struct {
	ModelID string `json:"modelId,omitempty"`
}

type streamAssistResponse struct {
	Answer      *streamAssistAnswer      `json:"answer,omitempty"`
	SessionInfo *streamAssistSessionInfo `json:"sessionInfo,omitempty"`
	Error       *googleJSONErrorBody     `json:"error,omitempty"`
}

type streamAssistAnswer struct {
	Name                            string                    `json:"name,omitempty"`
	State                           string                    `json:"state,omitempty"`
	AssistSkippedReasons            []string                  `json:"assistSkippedReasons,omitempty"`
	CustomerPolicyEnforcementResult *streamAssistPolicyResult `json:"customerPolicyEnforcementResult,omitempty"`
	Replies                         []streamAssistReply       `json:"replies,omitempty"`
}

type streamAssistPolicyResult struct {
	Verdict string `json:"verdict,omitempty"`
}

type streamAssistReply struct {
	GroundedContent *streamAssistGroundedContent `json:"groundedContent,omitempty"`
}

type streamAssistGroundedContent struct {
	Content               *streamAssistContent               `json:"content,omitempty"`
	TextGroundingMetadata *streamAssistTextGroundingMetadata `json:"textGroundingMetadata,omitempty"`
}

type streamAssistTextGroundingMetadata struct {
	References []streamAssistGroundingReference `json:"references,omitempty"`
}

type streamAssistGroundingReference struct {
	DocumentMetadata *streamAssistDocumentMetadata `json:"documentMetadata,omitempty"`
}

type streamAssistDocumentMetadata struct {
	Document string `json:"document,omitempty"`
	URI      string `json:"uri,omitempty"`
	Title    string `json:"title,omitempty"`
	Domain   string `json:"domain,omitempty"`
}

type streamAssistContent struct {
	Text    string `json:"text,omitempty"`
	Thought bool   `json:"thought,omitempty"`
	Role    string `json:"role,omitempty"`
}

type streamAssistSessionInfo struct {
	Session string `json:"session,omitempty"`
}

type enterpriseInlineAttachment struct {
	fileName string
	mimeType string
	data     []byte
}

type enterprisePreparedRequest struct {
	wire         streamAssistRequest
	pendingFiles []enterpriseInlineAttachment
	tools        []ToolDeclaration
	model        string
	sysHash      string
	prefixHash   string
	msgCount     int
	shimActive   bool
	snapGen      uint64
}

// DebugWireRequest implements WireRequestDebugger without mutating chain state.
// When called after GenerateContentStream with the same request (e.g. /chat
// debug), it returns the exact wire body that was transmitted (preserving
// chained session IDs, resolved dataStores, and fileIds) instead of synthesizing
// a post-commit bootstrap replay.
func (g *GeminiEnterpriseGenerator) DebugWireRequest(req *GenerateRequest) ([]byte, error) {
	if req == nil {
		return nil, fmt.Errorf("debug wire request: request is required")
	}
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("debug wire request: at least one message is required")
	}
	prep, err := g.prepareRequest(req)
	if err != nil {
		return nil, err
	}
	if !req.OneShot {
		key := enterpriseWireKey{
			model:      prep.model,
			sysHash:    prep.sysHash,
			prefixHash: prep.prefixHash,
		}
		if raw := g.lookupLastWire(key); len(raw) > 0 {
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, raw, "", "  "); err == nil {
				return pretty.Bytes(), nil
			}
			return raw, nil
		}
	}
	return json.MarshalIndent(prep.wire, "", "  ")
}

// GenerateContentStream implements ContentGenerator over Discovery Engine :streamAssist.
func (g *GeminiEnterpriseGenerator) GenerateContentStream(
	ctx context.Context,
	req *GenerateRequest,
) (<-chan StreamResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("generate content stream: request is required")
	}
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("generate content stream: at least one message is required")
	}
	prep, err := g.prepareRequest(req)
	if err != nil {
		return nil, err
	}

	ch := make(chan StreamResponse)
	go func() {
		defer close(ch)

		wire := prep.wire
		if len(g.dataStores) > 0 {
			projectRef := g.resolveProjectNumberForDataStores(ctx)
			wire.ToolsSpec = g.buildToolsSpec(projectRef)
		}
		if len(prep.pendingFiles) > 0 {
			sessName, fileIDs, upErr := g.uploadContextFiles(ctx, wire.Session, prep.pendingFiles)
			if upErr != nil {
				if !req.OneShot {
					g.commitChainIfCurrent(prep.snapGen, assistChainState{})
				}
				sendOrDone(ctx, ch, StreamResponse{Error: upErr})
				return
			}
			if sessName != "" {
				wire.Session = sessName
			}
			wire.FileIDs = fileIDs
		}

		body, err := json.Marshal(wire)
		if err != nil {
			sendOrDone(ctx, ch, StreamResponse{Error: fmt.Errorf("encode gemini enterprise request: %w", err)})
			return
		}
		if !req.OneShot {
			g.recordLastWire(enterpriseWireKey{
				model:      prep.model,
				sysHash:    prep.sysHash,
				prefixHash: prep.prefixHash,
			}, body)
		}

		targetURL := g.url
		if len(wire.FileIDs) > 0 && g.alphaURL != "" {
			targetURL = g.alphaURL
		}

		var (
			capturedSession string
			poisonedSession bool
		)
		err = runWithPreOutputRetry(ctx, g.providerID, ch, g.retryBackoffs, func() preOutputAttempt {
			capturedSession = ""
			poisonedSession = false
			res := g.streamOnce(ctx, targetURL, body, prep.shimActive, prep.tools, ch, &capturedSession, &poisonedSession)
			res.onTransportRetry = func() { closeIdleConnections(g.client) }
			return res
		})
		if err != nil || ctx.Err() != nil {
			if !req.OneShot {
				g.commitChainIfCurrent(prep.snapGen, assistChainState{})
			}
			if err != nil {
				sendOrDone(ctx, ch, StreamResponse{Error: err})
			}
			return
		}
		if !req.OneShot {
			if poisonedSession {
				// The server-side session retained hallucinated turns/tool
				// results that were truncated client-side. Drop the chain so
				// the next turn bootstraps cleanly from verified history.
				g.commitChainIfCurrent(prep.snapGen, assistChainState{})
				return
			}
			nextSession := strings.TrimSpace(capturedSession)
			if nextSession == "" {
				nextSession = wire.Session
			}
			if nextSession != "" {
				g.commitChainIfCurrent(prep.snapGen, assistChainState{
					sessionName: nextSession,
					model:       prep.model,
					sysHash:     prep.sysHash,
					prefixHash:  prep.prefixHash,
					syncedCount: prep.msgCount,
				})
			}
		}
	}()
	return ch, nil
}

func (g *GeminiEnterpriseGenerator) prepareRequest(req *GenerateRequest) (enterprisePreparedRequest, error) {
	model := g.model
	if strings.TrimSpace(req.Model) != "" {
		model = strings.TrimSpace(req.Model)
	}
	if model == "" {
		model = "default"
	}

	shimActive := g.toolsEnabled && len(req.Tools) > 0 && !req.OneShot
	effSys := g.effectiveSystemInstructions(req, shimActive)
	sysHash := sha256HexString(effSys)
	fullPrefixHash := hashEnterpriseMessages(req.Messages)

	var genSpec *streamAssistGenerationSpec
	if !strings.EqualFold(model, "default") {
		genSpec = &streamAssistGenerationSpec{ModelID: model}
	}
	toolsSpec := g.buildToolsSpec(g.conn.Project)

	if req.OneShot {
		queryText := buildBootstrapQueryText(effSys, req.Messages)
		return enterprisePreparedRequest{
			wire: streamAssistRequest{
				Query:          streamAssistQuery{Text: queryText},
				ToolsSpec:      toolsSpec,
				GenerationSpec: genSpec,
			},
			pendingFiles: collectEnterpriseInlineAttachments(req.Messages),
			model:        model,
			sysHash:      sysHash,
			prefixHash:   fullPrefixHash,
			msgCount:     len(req.Messages),
			shimActive:   false,
		}, nil
	}

	state, snapGen := g.snapshotChain()
	if canContinueEnterpriseChain(state, model, sysHash, req.Messages) {
		deltaMessages := req.Messages[state.syncedCount+1:]
		deltaText := formatEnterpriseTurnSlice(deltaMessages)
		return enterprisePreparedRequest{
			wire: streamAssistRequest{
				Session:        state.sessionName,
				Query:          streamAssistQuery{Text: deltaText},
				ToolsSpec:      toolsSpec,
				GenerationSpec: genSpec,
			},
			pendingFiles: collectEnterpriseInlineAttachments(deltaMessages),
			tools:        req.Tools,
			model:        model,
			sysHash:      sysHash,
			prefixHash:   fullPrefixHash,
			msgCount:     len(req.Messages),
			shimActive:   shimActive,
			snapGen:      snapGen,
		}, nil
	}

	queryText := buildBootstrapQueryText(effSys, req.Messages)
	return enterprisePreparedRequest{
		wire: streamAssistRequest{
			Query:          streamAssistQuery{Text: queryText},
			ToolsSpec:      toolsSpec,
			GenerationSpec: genSpec,
		},
		pendingFiles: collectEnterpriseInlineAttachments(req.Messages),
		tools:        req.Tools,
		model:        model,
		sysHash:      sysHash,
		prefixHash:   fullPrefixHash,
		msgCount:     len(req.Messages),
		shimActive:   shimActive,
		snapGen:      snapGen,
	}, nil
}

func (g *GeminiEnterpriseGenerator) buildToolsSpec(projectRef string) *streamAssistToolsSpec {
	if !g.webGrounding && len(g.dataStores) == 0 {
		return nil
	}
	spec := &streamAssistToolsSpec{}
	if g.webGrounding {
		spec.WebGroundingSpec = &streamAssistWebGroundingSpec{}
	}
	if len(g.dataStores) > 0 {
		proj := strings.TrimSpace(projectRef)
		if proj == "" {
			proj = g.conn.Project
		}
		dsSpecs := make([]streamAssistDataStoreSpec, 0, len(g.dataStores))
		for _, ds := range g.dataStores {
			if strings.Contains(ds, "/") {
				dsSpecs = append(dsSpecs, streamAssistDataStoreSpec{DataStore: ds})
			} else {
				full := fmt.Sprintf(
					"projects/%s/locations/%s/collections/%s/dataStores/%s",
					proj, g.conn.Location, g.conn.Collection, ds,
				)
				dsSpecs = append(dsSpecs, streamAssistDataStoreSpec{DataStore: full})
			}
		}
		spec.VertexAISearchSpec = &streamAssistVertexAISearchSpec{DataStoreSpecs: dsSpecs}
	}
	return spec
}

func (g *GeminiEnterpriseGenerator) hasBareDataStoreIDs() bool {
	for _, ds := range g.dataStores {
		if !strings.Contains(ds, "/") {
			return true
		}
	}
	return false
}

func isAllASCIIOnlyDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (g *GeminiEnterpriseGenerator) resolveProjectNumberForDataStores(ctx context.Context) string {
	if !g.hasBareDataStoreIDs() || isAllASCIIOnlyDigits(g.conn.Project) {
		return g.conn.Project
	}
	g.projectNumMu.Lock()
	if g.projectNumProbed {
		num := g.projectNumber
		g.projectNumMu.Unlock()
		if num != "" {
			return num
		}
		return g.conn.Project
	}
	g.projectNumMu.Unlock()

	engineURL, err := g.conn.EngineURL()
	if err != nil {
		return g.conn.Project
	}
	probeCtx, cancel := context.WithTimeout(ctx, enterpriseEngineProbeTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(probeCtx, http.MethodGet, engineURL, nil)
	if err != nil {
		return g.conn.Project
	}
	httpReq.Header.Set("Accept", "application/json")
	resp, err := g.client.Do(httpReq)
	if err != nil {
		return g.conn.Project
	}
	defer func() { _ = resp.Body.Close() }()
	var discovered string
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var eng struct {
			Name string `json:"name"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, maxEnterpriseErrorBodyBytes)).Decode(&eng) == nil {
			segs := strings.Split(strings.TrimPrefix(strings.TrimSpace(eng.Name), "/"), "/")
			if len(segs) >= 2 && segs[0] == "projects" && isAllASCIIOnlyDigits(segs[1]) {
				discovered = segs[1]
			}
		}
	}
	g.projectNumMu.Lock()
	g.projectNumProbed = true
	g.projectNumber = discovered
	g.projectNumMu.Unlock()
	if discovered != "" {
		return discovered
	}
	return g.conn.Project
}

func collectEnterpriseInlineAttachments(messages []Message) []enterpriseInlineAttachment {
	var out []enterpriseInlineAttachment
	for _, msg := range messages {
		for _, p := range msg.Parts {
			if p.InlineData == nil || len(p.InlineData.Data) == 0 {
				continue
			}
			mimeType := strings.TrimSpace(p.InlineData.MIMEType)
			if mimeType == "" {
				mimeType = "application/octet-stream"
			}
			out = append(out, enterpriseInlineAttachment{
				fileName: defaultContextFileName(len(out)+1, mimeType),
				mimeType: mimeType,
				data:     p.InlineData.Data,
			})
		}
	}
	return out
}

func defaultContextFileName(index int, mimeType string) string {
	ext := ".bin"
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/png":
		ext = ".png"
	case "image/jpeg", "image/jpg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	case "application/pdf":
		ext = ".pdf"
	}
	return fmt.Sprintf("attachment-%d%s", index, ext)
}

func (g *GeminiEnterpriseGenerator) uploadContextFiles(
	ctx context.Context,
	sessionResource string,
	files []enterpriseInlineAttachment,
) (string, []string, error) {
	sess := strings.TrimSpace(sessionResource)
	fileIDs := make([]string, 0, len(files))
	for _, f := range files {
		nextSess, fileID, err := g.addContextFile(ctx, sess, f)
		if err != nil {
			return "", nil, err
		}
		if nextSess != "" {
			sess = nextSess
		}
		if fileID != "" {
			fileIDs = append(fileIDs, fileID)
		}
	}
	return sess, fileIDs, nil
}

func (g *GeminiEnterpriseGenerator) addContextFile(
	ctx context.Context,
	sessionResource string,
	att enterpriseInlineAttachment,
) (string, string, error) {
	targetURL, err := g.conn.AddContextFileURL(sessionResource)
	if err != nil {
		return "", "", err
	}
	payload, err := json.Marshal(addContextFileRequest{
		FileName:     att.fileName,
		MimeType:     att.mimeType,
		FileContents: base64.StdEncoding.EncodeToString(att.data),
	})
	if err != nil {
		return "", "", fmt.Errorf("encode addContextFile request: %w", err)
	}
	uploadCtx, cancel := context.WithTimeout(ctx, enterpriseContextFileTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(uploadCtx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return "", "", fmt.Errorf("create addContextFile request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := g.client.Do(httpReq)
	if err != nil {
		return "", "", mapHTTPTransportError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxEnterpriseErrorBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if len(raw) == 0 && readErr != nil {
			raw = []byte(readErr.Error())
		}
		return "", "", explainEnterpriseHTTPError(resp.StatusCode, raw, g.conn)
	}
	if readErr != nil {
		return "", "", fmt.Errorf("read addContextFile response: %w", readErr)
	}
	var out addContextFileResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", fmt.Errorf("decode addContextFile response: %w", err)
	}
	if strings.TrimSpace(out.FileID) == "" {
		return "", "", errors.New("gemini enterprise addContextFile returned an empty fileId")
	}
	return strings.TrimSpace(out.Session), strings.TrimSpace(out.FileID), nil
}

func canContinueEnterpriseChain(state assistChainState, model, sysHash string, messages []Message) bool {
	if state.sessionName == "" || state.syncedCount <= 0 {
		return false
	}
	if state.model != model || state.sysHash != sysHash {
		return false
	}
	if len(messages) < state.syncedCount+2 {
		return false
	}
	if hashEnterpriseMessages(messages[:state.syncedCount]) != state.prefixHash {
		return false
	}
	syncedReply := messages[state.syncedCount]
	if syncedReply.Role != RoleModel || config.NormalizeProviderID(syncedReply.Provider) != string(config.BuiltInGeminiEnterprise) {
		return false
	}
	for _, trailing := range messages[state.syncedCount+1:] {
		if trailing.Role != RoleUser {
			return false
		}
	}
	return true
}

type enterpriseToolDecl struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

func (g *GeminiEnterpriseGenerator) effectiveSystemInstructions(req *GenerateRequest, shimActive bool) string {
	base := strings.TrimSpace(req.SystemInstruction)
	if g.systemPromptOverride != "" {
		base = g.systemPromptOverride
	}
	if !shimActive {
		return base
	}
	decls := make([]enterpriseToolDecl, 0, len(req.Tools))
	for _, t := range req.Tools {
		params := t.Parameters
		if params == nil {
			params = emptyObjectSchema
		}
		decls = append(decls, enterpriseToolDecl{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  params,
		})
	}
	toolsJSON, err := json.Marshal(decls)
	if err != nil {
		toolsJSON = []byte("[]")
	}
	toolBlock := "<sagittarius_tools>\n" +
		"You can invoke the following JSON-Schema workspace tools when needed:\n" +
		string(toolsJSON) + "\n\n" +
		"Strict tool invocation rules:\n" +
		"1. To call a tool, output ONLY valid JSON wrapped in " + openSagittariusToolCallTag + "..." + closeSagittariusToolCallTag + ":\n" +
		openSagittariusToolCallTag + `{"name":"tool_name","arguments":{"key":"value"}}` + closeSagittariusToolCallTag + "\n" +
		"2. Do NOT wrap " + openSagittariusToolCallTag + " tags inside markdown code fences.\n" +
		"3. After emitting your final " + closeSagittariusToolCallTag + " tag for this turn, STOP generating immediately. Do NOT output any text, explanation, or summary after a tool call.\n" +
		"4. NEVER generate " + enterpriseToolResultTagPrefix + ">, [User], or [Assistant] tags, and NEVER fabricate, predict, or simulate tool outputs or subsequent turns. Only the host executes tools and returns real " + enterpriseToolResultTagPrefix + "> blocks in the next turn.\n" +
		"</sagittarius_tools>"
	if base == "" {
		return toolBlock
	}
	return base + "\n\n" + toolBlock
}

func buildBootstrapQueryText(effSys string, messages []Message) string {
	tailStart := len(messages)
	for tailStart > 0 && messages[tailStart-1].Role == RoleUser {
		tailStart--
	}
	if tailStart == len(messages) && len(messages) > 0 {
		tailStart = len(messages) - 1
	}

	historyMsgs := messages[:tailStart]
	currentMsgs := messages[tailStart:]

	var sections []string
	if effSys != "" {
		sections = append(sections, "<system_instructions>\n"+effSys+"\n</system_instructions>")
	}
	if len(historyMsgs) > 0 {
		if hist := formatEnterpriseHistory(historyMsgs); hist != "" {
			sections = append(sections, "<conversation_history>\n"+hist+"\n</conversation_history>")
		}
	}
	userReq := formatEnterpriseTurnSlice(currentMsgs)
	sections = append(sections, "<user_request>\n"+userReq+"\n</user_request>")
	return strings.Join(sections, "\n\n")
}

func formatEnterpriseHistory(messages []Message) string {
	var blocks []string
	for _, msg := range messages {
		body := formatEnterpriseMessageParts(msg.Role, msg.Parts)
		if strings.TrimSpace(body) == "" {
			continue
		}
		roleLabel := "User"
		if msg.Role == RoleModel {
			roleLabel = "Assistant"
		}
		blocks = append(blocks, "["+roleLabel+"]\n"+body)
	}
	return strings.Join(blocks, "\n\n")
}

func formatEnterpriseTurnSlice(messages []Message) string {
	var blocks []string
	for _, msg := range messages {
		if body := formatEnterpriseMessageParts(msg.Role, msg.Parts); strings.TrimSpace(body) != "" {
			blocks = append(blocks, body)
		}
	}
	return strings.Join(blocks, "\n\n")
}

func formatEnterpriseMessageParts(role Role, parts []Part) string {
	hasStructured := false
	for _, p := range parts {
		if p.FunctionCall != nil || p.FunctionResponse != nil {
			hasStructured = true
			break
		}
	}
	var frags []string
	for _, p := range parts {
		switch {
		case p.FunctionResponse != nil:
			frags = append(frags, formatEnterpriseToolResult(p.FunctionResponse))
		case p.FunctionCall != nil:
			if call := formatEnterpriseToolCall(p.FunctionCall); call != "" {
				frags = append(frags, call)
			}
		case p.Text != "":
			text := p.Text
			if role == RoleModel {
				text = sanitizeEnterpriseModelHistoryText(text)
			}
			if hasStructured && strings.TrimSpace(text) == "" {
				continue
			}
			if text != "" {
				frags = append(frags, text)
			}
		}
	}
	return strings.Join(frags, "\n")
}

// sanitizeEnterpriseModelHistoryText strips any legacy hallucinated
// [User]/<sagittarius_tool_result> continuation that may have been persisted in
// an older session transcript before replay into <conversation_history>.
func sanitizeEnterpriseModelHistoryText(text string) string {
	idx := findPreCallHallucinationOutsideCodeFence(text, false, true)
	if idx < 0 {
		return text
	}
	return strings.TrimRight(text[:idx], " \t\r\n")
}

func formatEnterpriseToolCall(tc *ToolCall) string {
	args := withoutInternalCallID(tc.Args)
	if args == nil {
		args = map[string]any{}
	}
	payload, err := json.Marshal(struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}{
		Name:      tc.Name,
		Arguments: args,
	})
	if err != nil {
		return ""
	}
	return openSagittariusToolCallTag + string(payload) + closeSagittariusToolCallTag
}

func formatEnterpriseToolResult(fr *FunctionResponse) string {
	respMap := fr.Response
	if respMap == nil {
		respMap = map[string]any{}
	}
	payload, err := json.Marshal(respMap)
	if err != nil {
		payload = []byte("{}")
	}
	body := string(payload)
	if len(fr.Images) > 0 {
		var notes []string
		for _, img := range fr.Images {
			mime := img.MIMEType
			if mime == "" {
				mime = "image"
			}
			notes = append(notes, fmt.Sprintf("[image omitted: %s, unsupported by wire]", mime))
		}
		body += "\n" + strings.Join(notes, "\n")
	}
	return fmt.Sprintf(
		`<sagittarius_tool_result id=%q name=%q>%s</sagittarius_tool_result>`,
		fr.CallID, fr.Name, body,
	)
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type canonicalMessageDigest struct {
	Role     Role                  `json:"role"`
	Provider string                `json:"provider,omitempty"`
	Parts    []canonicalPartDigest `json:"parts"`
}

type canonicalPartDigest struct {
	Text         string         `json:"text,omitempty"`
	CallID       string         `json:"callId,omitempty"`
	CallName     string         `json:"callName,omitempty"`
	CallArgs     map[string]any `json:"callArgs,omitempty"`
	RespCallID   string         `json:"respCallId,omitempty"`
	RespName     string         `json:"respName,omitempty"`
	RespBody     map[string]any `json:"respBody,omitempty"`
	RespImages   int            `json:"respImages,omitempty"`
	InlineMIME   string         `json:"inlineMime,omitempty"`
	InlineLength int            `json:"inlineLen,omitempty"`
}

func hashEnterpriseMessages(messages []Message) string {
	h := sha256.New()
	_, _ = h.Write([]byte{'['})
	for i, m := range messages {
		if i > 0 {
			_, _ = h.Write([]byte{','})
		}
		parts := make([]canonicalPartDigest, 0, len(m.Parts))
		for _, p := range m.Parts {
			var pd canonicalPartDigest
			pd.Text = p.Text
			if p.FunctionCall != nil {
				pd.CallID = p.FunctionCall.ID
				pd.CallName = p.FunctionCall.Name
				pd.CallArgs = withoutInternalCallID(p.FunctionCall.Args)
			}
			if p.FunctionResponse != nil {
				pd.RespCallID = p.FunctionResponse.CallID
				pd.RespName = p.FunctionResponse.Name
				pd.RespBody = p.FunctionResponse.Response
				pd.RespImages = len(p.FunctionResponse.Images)
			}
			if p.InlineData != nil {
				pd.InlineMIME = p.InlineData.MIMEType
				pd.InlineLength = len(p.InlineData.Data)
			}
			parts = append(parts, pd)
		}
		digest := canonicalMessageDigest{
			Role:     m.Role,
			Provider: config.NormalizeProviderID(m.Provider),
			Parts:    parts,
		}
		if err := jsonv2.MarshalWrite(h, digest, json.DefaultOptionsV1()); err != nil {
			return ""
		}
	}
	_, _ = h.Write([]byte{']'})
	var sum [sha256.Size]byte
	return hex.EncodeToString(h.Sum(sum[:0]))
}
