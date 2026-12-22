package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	maxEnterpriseErrorBodyBytes         = 64 * 1024
	maxEnterpriseSSEScannerBytes        = 2 * 1024 * 1024
	maxEnterpriseUnexpectedPreviewBytes = 256
)

var (
	sseDataPrefix      = []byte("data:")
	sseDataSpacePrefix = []byte("data: ")
	sseDataDoneLine    = []byte("data: [DONE]")
	sseDoneBytes       = []byte("[DONE]")
	sseEventPrefix     = []byte("event:")
	sseIDPrefix        = []byte("id:")
	sseRetryPrefix     = []byte("retry:")
)

func (g *GeminiEnterpriseGenerator) streamOnce(
	ctx context.Context,
	targetURL string,
	body []byte,
	shimActive bool,
	tools []ToolDeclaration,
	ch chan<- StreamResponse,
	capturedSession *string,
	poisonedSession *bool,
) (res preOutputAttempt) {
	streamCtx := ctx
	if g.timeout > 0 {
		var cancel context.CancelFunc
		streamCtx, cancel = context.WithTimeout(ctx, g.timeout)
		defer cancel()
	}
	// gemini-enterprise exposes firstTokenTimeout (not connectTimeout) in
	// /providers; dial/TLS hangs are bounded by newProviderTransport().
	guard := newStallGuard(streamCtx, g.providerID, 0, g.firstTokenTimeout)
	defer guard.stop()
	defer func() { res.err = guard.classify(res.err) }()
	guard.headersReceived()
	streamCtx = guard.ctx

	// Derive a dedicated request context so truncating a hallucinated
	// continuation can abort the HTTP stream immediately without cancelling
	// streamCtx (which still delivers rescued ToolCalls and Done to ch).
	reqCtx, cancelReq := context.WithCancel(streamCtx)
	defer cancelReq()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return preOutputAttempt{err: fmt.Errorf("create Gemini Enterprise request: %w", err)}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")

	resp, err := g.client.Do(httpReq)
	if err != nil {
		return preOutputAttempt{err: mapHTTPTransportError(err)}
	}
	defer func() {
		// Read-only HTTP response stream teardown.
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawErr, readErr := io.ReadAll(io.LimitReader(resp.Body, maxEnterpriseErrorBodyBytes))
		if len(rawErr) == 0 && readErr != nil {
			rawErr = []byte(readErr.Error())
		}
		retryable, retryAfter := classifyRetryableHTTPStatus(resp.StatusCode, string(rawErr), resp.Header.Get("Retry-After"))
		return preOutputAttempt{
			retryable:  retryable,
			retryAfter: retryAfter,
			err:        explainEnterpriseHTTPError(resp.StatusCode, rawErr, g.conn),
		}
	}

	emitted := false
	emittedNonWhitespaceText := false
	filter := newEnterpriseToolStreamFilter(tools)
	var groundingSources []enterpriseGroundingSource
	seenSourceKeys := make(map[string]struct{})

	emitChunk := func(sr StreamResponse) bool {
		if chunkEmitsVisibleOutput(sr) {
			emitted = true
		}
		if strings.TrimSpace(sr.TextDelta) != "" {
			emittedNonWhitespaceText = true
		}
		return sendOrDone(streamCtx, ch, sr)
	}

	handleAssistChunk := func(chunk streamAssistResponse) error {
		if chunk.Error != nil {
			return explainEnterpriseAPIError(chunk.Error.Code, chunk.Error.Status, chunk.Error.Message, chunk.Error.reasons(), g.conn)
		}
		if chunk.SessionInfo != nil {
			if s := strings.TrimSpace(chunk.SessionInfo.Session); s != "" {
				*capturedSession = s
			}
		}
		if chunk.Answer == nil {
			return nil
		}
		if chunk.Answer.CustomerPolicyEnforcementResult != nil &&
			strings.EqualFold(strings.TrimSpace(chunk.Answer.CustomerPolicyEnforcementResult.Verdict), "BLOCK") {
			return errors.New("gemini enterprise response blocked by customer policy enforcement (Model Armor verdict: BLOCK)")
		}
		if strings.EqualFold(strings.TrimSpace(chunk.Answer.State), "FAILED") {
			if len(chunk.Answer.AssistSkippedReasons) > 0 {
				return fmt.Errorf(
					"gemini enterprise streamAssist failed (state=FAILED, reasons=%s)",
					strings.Join(chunk.Answer.AssistSkippedReasons, ", "),
				)
			}
			return errors.New("gemini enterprise streamAssist failed (state=FAILED)")
		}

		for _, reply := range chunk.Answer.Replies {
			if reply.GroundedContent == nil {
				continue
			}
			if reply.GroundedContent.TextGroundingMetadata != nil {
				collectEnterpriseGroundingSources(
					reply.GroundedContent.TextGroundingMetadata.References,
					seenSourceKeys,
					&groundingSources,
				)
			}
			content := reply.GroundedContent.Content
			if content == nil || content.Text == "" {
				continue
			}
			guard.firstOutput()
			if content.Thought {
				if !emitChunk(StreamResponse{ReasoningDelta: content.Text}) {
					return streamCtx.Err()
				}
				continue
			}
			if shimActive {
				safe, stopped := filter.push(content.Text)
				if safe != "" {
					if !emitChunk(StreamResponse{TextDelta: safe}) {
						return streamCtx.Err()
					}
				}
				if stopped {
					cancelReq()
					return errEnterpriseHallucinatedStop
				}
			} else {
				if !emitChunk(StreamResponse{TextDelta: content.Text}) {
					return streamCtx.Err()
				}
			}
		}
		return nil
	}

	if err := readStreamAssistBody(resp.Body, handleAssistChunk); err != nil {
		truncated := errors.Is(err, errEnterpriseHallucinatedStop) || (filter.stopped && streamCtx.Err() == nil)
		if !truncated {
			if errors.Is(err, context.Canceled) && streamCtx.Err() != nil {
				return preOutputAttempt{emitted: emitted, err: streamCtx.Err()}
			}
			return preOutputAttempt{emitted: emitted, err: err}
		}
	}

	var toolCalls []ToolCall
	var hallucinated bool
	if shimActive {
		var trailingProse string
		var toolCallErr *EnterpriseToolCallError
		trailingProse, toolCalls, hallucinated, toolCallErr = filter.finish()
		if toolCallErr != nil {
			*poisonedSession = true
			slog.Warn("gemini enterprise rejected unrepairable or truncated tool call",
				"provider", g.providerID,
				"tool", toolCallErr.ToolName,
				"truncated", toolCallErr.Truncated,
				"err", toolCallErr.Cause,
			)
			return preOutputAttempt{emitted: true, err: toolCallErr}
		}
		if hallucinated {
			*poisonedSession = true
			slog.Warn("gemini enterprise stream truncated hallucinated continuation",
				"provider", g.providerID,
				"rescued_tool_calls", len(toolCalls),
				"had_prose", emittedNonWhitespaceText || strings.TrimSpace(trailingProse) != "",
			)
		}
		if trailingProse != "" {
			if !emitChunk(StreamResponse{TextDelta: trailingProse}) {
				return preOutputAttempt{emitted: emitted, err: streamCtx.Err()}
			}
		}
		if len(toolCalls) > 0 {
			if !emitChunk(StreamResponse{ToolCalls: toolCalls}) {
				return preOutputAttempt{emitted: emitted, err: streamCtx.Err()}
			}
		}
	}

	if len(toolCalls) == 0 && len(groundingSources) > 0 {
		if footer := formatEnterpriseGroundingSources(groundingSources); footer != "" {
			if !emitChunk(StreamResponse{TextDelta: footer}) {
				return preOutputAttempt{emitted: emitted, err: streamCtx.Err()}
			}
		}
	}

	if stall := guard.classify(nil); stall != nil {
		return preOutputAttempt{emitted: emitted, err: stall}
	}
	doneResp := StreamResponse{Done: true}
	if hallucinated && len(toolCalls) == 0 && !emittedNonWhitespaceText {
		doneResp.FinishReason = "malformed_response"
	}
	if !sendOrDone(streamCtx, ch, doneResp) {
		return preOutputAttempt{emitted: emitted, err: streamCtx.Err()}
	}
	return preOutputAttempt{emitted: emitted}
}

type enterpriseGroundingSource struct {
	title string
	uri   string
}

func collectEnterpriseGroundingSources(
	refs []streamAssistGroundingReference,
	seen map[string]struct{},
	out *[]enterpriseGroundingSource,
) {
	for _, ref := range refs {
		if ref.DocumentMetadata == nil {
			continue
		}
		uri := strings.TrimSpace(ref.DocumentMetadata.URI)
		title := strings.TrimSpace(ref.DocumentMetadata.Title)
		domain := strings.TrimSpace(ref.DocumentMetadata.Domain)
		if uri != "" && !isSafeCitationURI(uri) {
			uri = ""
		}
		if title == "" {
			title = domain
		}
		if title == "" {
			title = uri
		}
		if title == "" && uri == "" {
			continue
		}
		key := uri
		if key == "" {
			key = "title:" + strings.ToLower(title)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		*out = append(*out, enterpriseGroundingSource{title: title, uri: uri})
	}
}

func isSafeCitationURI(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://")
}

func formatEnterpriseGroundingSources(sources []enterpriseGroundingSource) string {
	if len(sources) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n**Sources:**\n")
	for _, s := range sources {
		safeTitle := strings.NewReplacer("[", `\[`, "]", `\]`, "\n", " ", "\r", " ").Replace(s.title)
		if s.uri != "" {
			fmt.Fprintf(&b, "- [%s](%s)\n", safeTitle, s.uri)
		} else {
			fmt.Fprintf(&b, "- %s\n", safeTitle)
		}
	}
	return b.String()
}

func readStreamAssistBody(r io.Reader, onChunk func(streamAssistResponse) error) error {
	br := bufio.NewReaderSize(r, 64*1024)
	first, ok, err := peekFirstNonWhitespaceByte(br)
	if err != nil {
		return fmt.Errorf("read streamAssist response: %w", err)
	}
	if !ok {
		return nil
	}

	switch first {
	case '[':
		return decodeStreamAssistJSONArray(br, onChunk)
	case '{':
		return decodeStreamAssistJSONObjects(br, onChunk)
	default:
		return decodeStreamAssistSSE(br, onChunk)
	}
}

func peekFirstNonWhitespaceByte(br *bufio.Reader) (byte, bool, error) {
	// Strip optional leading UTF-8 BOM (EF BB BF).
	if bom, err := br.Peek(3); err == nil && bom[0] == 0xef && bom[1] == 0xbb && bom[2] == 0xbf {
		if _, dErr := br.Discard(3); dErr != nil {
			return 0, false, dErr
		}
	}
	for {
		b, err := br.ReadByte()
		if errors.Is(err, io.EOF) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			if uErr := br.UnreadByte(); uErr != nil {
				return 0, false, uErr
			}
			return b, true, nil
		}
	}
}

func decodeStreamAssistJSONArray(r io.Reader, onChunk func(streamAssistResponse) error) error {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("decode streamAssist JSON array start: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return fmt.Errorf("decode streamAssist JSON stream: expected '[', got %v", tok)
	}
	for dec.More() {
		var chunk streamAssistResponse
		if err := dec.Decode(&chunk); err != nil {
			return fmt.Errorf("decode streamAssist chunk: %w", err)
		}
		if err := onChunk(chunk); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("decode streamAssist JSON array end: %w", err)
	}
	return nil
}

func decodeStreamAssistJSONObjects(r io.Reader, onChunk func(streamAssistResponse) error) error {
	dec := json.NewDecoder(r)
	for {
		var chunk streamAssistResponse
		err := dec.Decode(&chunk)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("decode streamAssist JSON object: %w", err)
		}
		if err := onChunk(chunk); err != nil {
			return err
		}
	}
}

func decodeStreamAssistSSE(r io.Reader, onChunk func(streamAssistResponse) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxEnterpriseSSEScannerBytes)

	var (
		eventBuf      bytes.Buffer
		unexpectedBuf strings.Builder
		sawData       bool
	)
	recordUnexpected := func(line []byte) {
		if unexpectedBuf.Len() >= maxEnterpriseUnexpectedPreviewBytes {
			return
		}
		if unexpectedBuf.Len() > 0 && unexpectedBuf.Len() < maxEnterpriseUnexpectedPreviewBytes {
			unexpectedBuf.WriteByte(' ')
		}
		rem := maxEnterpriseUnexpectedPreviewBytes - unexpectedBuf.Len()
		if rem > 0 {
			unexpectedBuf.WriteString(truncateUTF8Bytes(string(line), rem))
		}
	}

	flushEvent := func() error {
		payload := bytes.TrimSpace(eventBuf.Bytes())
		if len(payload) == 0 || bytes.Equal(payload, sseDoneBytes) {
			eventBuf.Reset()
			return nil
		}
		var chunk streamAssistResponse
		err := json.Unmarshal(payload, &chunk)
		eventBuf.Reset()
		if err != nil {
			return fmt.Errorf("decode streamAssist SSE data: %w", err)
		}
		return onChunk(chunk)
	}

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			if err := flushEvent(); err != nil {
				return err
			}
			continue
		}
		if line[0] == ':' {
			continue
		}
		if bytes.HasPrefix(line, sseEventPrefix) || bytes.HasPrefix(line, sseIDPrefix) || bytes.HasPrefix(line, sseRetryPrefix) {
			continue
		}
		rawData, ok := bytes.CutPrefix(line, sseDataPrefix)
		if !ok {
			recordUnexpected(line)
			continue
		}
		sawData = true
		data := bytes.TrimSpace(rawData)
		if bytes.Equal(data, sseDoneBytes) {
			return flushEvent()
		}
		if eventBuf.Len() > 0 {
			eventBuf.WriteByte('\n')
		}
		eventBuf.Write(data)
		if json.Valid(eventBuf.Bytes()) {
			if err := flushEvent(); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read streamAssist SSE stream: %w", err)
	}
	if err := flushEvent(); err != nil {
		return err
	}
	if !sawData && unexpectedBuf.Len() > 0 {
		return fmt.Errorf(
			"gemini enterprise streamAssist returned unexpected non-JSON/SSE body (possible SSO login page or proxy error): %q",
			unexpectedBuf.String(),
		)
	}
	return nil
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

type googleJSONErrorEnvelope struct {
	Error *googleJSONErrorBody `json:"error"`
}

type googleJSONErrorBody struct {
	Code    int                     `json:"code"`
	Message string                  `json:"message"`
	Status  string                  `json:"status"`
	Details []googleJSONErrorDetail `json:"details"`
}

type googleJSONErrorDetail struct {
	Reason string `json:"reason"`
}

func (b *googleJSONErrorBody) reasons() []string {
	if b == nil {
		return nil
	}
	var out []string
	for _, d := range b.Details {
		if r := strings.TrimSpace(d.Reason); r != "" {
			out = append(out, r)
		}
	}
	return out
}

func explainEnterpriseHTTPError(httpStatus int, raw []byte, conn GeminiEnterpriseConnection) error {
	trimmed := bytes.TrimSpace(stripBOM(raw))
	var parsed *googleJSONErrorBody

	if len(trimmed) > 0 {
		switch trimmed[0] {
		case '{':
			var env googleJSONErrorEnvelope
			if err := json.Unmarshal(trimmed, &env); err == nil && env.Error != nil {
				parsed = env.Error
			}
		case '[':
			var arr []googleJSONErrorEnvelope
			if err := json.Unmarshal(trimmed, &arr); err == nil && len(arr) > 0 && arr[0].Error != nil {
				parsed = arr[0].Error
			}
		}
	}

	status := ""
	msg := ""
	var reasons []string
	if parsed != nil {
		status = strings.TrimSpace(parsed.Status)
		msg = strings.TrimSpace(parsed.Message)
		reasons = parsed.reasons()
	}
	if msg == "" {
		msg = extractHTTPErrorMessage(string(trimmed))
	}
	return explainEnterpriseAPIError(httpStatus, status, msg, reasons, conn)
}

func explainEnterpriseAPIError(
	httpStatus int,
	apiStatus string,
	msg string,
	reasons []string,
	conn GeminiEnterpriseConnection,
) error {
	combinedLower := strings.ToLower(msg + " " + apiStatus + " " + strings.Join(reasons, " "))

	if isOverflowMessage(combinedLower) {
		return wrapContextOverflow(msg)
	}

	switch {
	case httpStatus == http.StatusForbidden &&
		(strings.Contains(combinedLower, "user_project_denied") ||
			strings.Contains(combinedLower, "quota project") ||
			strings.Contains(combinedLower, "serviceusage.services.use")):
		return fmt.Errorf(
			"gemini enterprise quota project %s rejected the request (403 USER_PROJECT_DENIED): %s. "+
				"Run `gcloud auth application-default set-quota-project %s` and ensure your user has %s and %s enabled",
			conn.QuotaProject, msg, conn.Project, EnterpriseQuotaRole, enterpriseAPIService,
		)

	case httpStatus == http.StatusForbidden &&
		(strings.Contains(combinedLower, "service_disabled") ||
			strings.Contains(combinedLower, "has not been used in project") ||
			strings.Contains(combinedLower, "it is disabled")):
		return fmt.Errorf(
			"the Discovery Engine API is not enabled in project %s: %s. "+
				"Enable it with: gcloud services enable %s --project %s",
			conn.Project, msg, enterpriseAPIService, conn.Project,
		)

	case httpStatus == http.StatusForbidden || strings.EqualFold(apiStatus, "PERMISSION_DENIED"):
		return fmt.Errorf(
			"gemini enterprise permission denied on project %s (403 PERMISSION_DENIED): %s. "+
				"Verify your user holds an active Gemini Enterprise seat license plus %s and %s on project %s",
			conn.Project, msg, EnterpriseRequiredRole, EnterpriseQuotaRole, conn.Project,
		)

	case httpStatus == http.StatusUnauthorized || strings.EqualFold(apiStatus, "UNAUTHENTICATED"):
		return fmt.Errorf(
			"%w: Gemini Enterprise rejected the OAuth/ADC credentials (%s). Re-authenticate with `gcloud auth application-default login`",
			ErrInvalidAPIKey, msg,
		)

	case (httpStatus == http.StatusNotFound || strings.EqualFold(apiStatus, "NOT_FOUND")) &&
		strings.Contains(combinedLower, "method not found"):
		return fmt.Errorf(
			"gemini enterprise API method not found (HTTP %d): %s. "+
				"The requested Discovery Engine endpoint or API version is not enabled for engine %q in project %s",
			httpStatus, msg, conn.Engine, conn.Project,
		)

	case httpStatus == http.StatusNotFound || strings.EqualFold(apiStatus, "NOT_FOUND"):
		return fmt.Errorf(
			"%w: Gemini Enterprise engine %q (location %q, assistant %q) was not found in project %s: %s. "+
				"Verify the Engine / App ID and multi-region (global, us, or eu) in Cloud Console -> Agentspace / Gemini Enterprise -> Apps",
			ErrModelNotFound, conn.Engine, conn.Location, conn.Assistant, conn.Project, msg,
		)

	case httpStatus == http.StatusTooManyRequests || strings.EqualFold(apiStatus, "RESOURCE_EXHAUSTED"):
		if msg == "" {
			msg = "quota or rate limit exceeded"
		}
		return fmt.Errorf("%w: %s", ErrQuotaExceeded, msg)
	}

	if httpStatus >= 500 {
		return &httpStatusError{Status: httpStatus, Message: msg}
	}
	if strings.Contains(combinedLower, "webgrounding") ||
		strings.Contains(combinedLower, "web_grounding") ||
		strings.Contains(combinedLower, "web grounding") {
		return fmt.Errorf(
			"gemini enterprise error (HTTP %d): %s (web grounding may be disabled on this Gemini Enterprise app; set webGrounding to false in Settings -> Providers -> Gemini Enterprise -> Advanced)",
			httpStatus, msg,
		)
	}
	if apiStatus != "" && msg != "" {
		return fmt.Errorf("gemini enterprise error (HTTP %d %s): %s", httpStatus, apiStatus, msg)
	}
	if msg != "" {
		return fmt.Errorf("gemini enterprise error (HTTP %d): %s", httpStatus, msg)
	}
	return &httpStatusError{Status: httpStatus}
}
