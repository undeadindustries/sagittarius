package googlechat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	chat "google.golang.org/api/chat/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

// DefaultBaseURL is the Google Chat REST API v1 root endpoint.
const (
	DefaultBaseURL         = "https://chat.googleapis.com"
	maxChatResponseBytes   = 4 << 20
	defaultSpaceRatePeriod = 1 * time.Second
	defaultSpaceRateBurst  = 2
	maxRetryAttempts       = 3
)

// Client is the interface for Google Chat API operations.
type Client interface {
	CreateMessage(ctx context.Context, space string, msg *Message) (*Message, error)
	PatchMessage(ctx context.Context, name string, msg *Message, updateMask string) (*Message, error)
	DeleteMessage(ctx context.Context, name string) error
	DownloadAttachment(ctx context.Context, attachmentName, resourceName string, maxBytes int64) ([]byte, string, error)
}

// spaceRateLimiter enforces a per-space token bucket using stdlib primitives
// so outbound message bursts respect Google Chat's 1 req/s per-space quota.
type spaceRateLimiter struct {
	mu      sync.Mutex
	period  time.Duration
	burst   float64
	buckets map[string]*tokenBucket
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newSpaceRateLimiter(period time.Duration, burst int) *spaceRateLimiter {
	if period <= 0 {
		period = defaultSpaceRatePeriod
	}
	if burst <= 0 {
		burst = defaultSpaceRateBurst
	}
	return &spaceRateLimiter{
		period:  period,
		burst:   float64(burst),
		buckets: make(map[string]*tokenBucket),
	}
}

func (l *spaceRateLimiter) wait(ctx context.Context, key string) error {
	if l == nil || l.period <= 0 {
		return nil
	}
	for {
		l.mu.Lock()
		now := time.Now()
		b, ok := l.buckets[key]
		if !ok {
			b = &tokenBucket{tokens: l.burst, last: now}
			l.buckets[key] = b
		}
		elapsed := now.Sub(b.last)
		if elapsed > 0 {
			b.tokens += float64(elapsed) / float64(l.period)
			if b.tokens > l.burst {
				b.tokens = l.burst
			}
			b.last = now
		}
		if b.tokens >= 1.0 {
			b.tokens -= 1.0
			l.mu.Unlock()
			return nil
		}
		need := time.Duration((1.0 - b.tokens) * float64(l.period))
		if need < time.Millisecond {
			need = time.Millisecond
		}
		l.mu.Unlock()

		timer := time.NewTimer(need)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// RESTClient communicates with the Google Chat API via google.golang.org/api/chat/v1.
type RESTClient struct {
	svc           *chat.Service
	limiter       *spaceRateLimiter
	retryBackoffs []time.Duration
}

// NewRESTClient constructs a RESTClient backed by google.golang.org/api/chat/v1.
// baseURL is optional (for tests or private gateways); a trailing "/v1" is
// normalized automatically because chat/v1 appends "/v1/..." to its BasePath.
func NewRESTClient(httpClient *http.Client, baseURL string) *RESTClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	endpoint := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	endpoint = strings.TrimSuffix(endpoint, "/v1")
	if endpoint == "" {
		endpoint = DefaultBaseURL
	}

	svc, err := chat.NewService(
		context.Background(),
		option.WithHTTPClient(httpClient),
		option.WithEndpoint(endpoint+"/"),
	)
	if err != nil {
		// WithHTTPClient + WithEndpoint performs no network I/O and only fails
		// on nil client; fallback keeps constructor signature infallible.
		svc = &chat.Service{BasePath: endpoint + "/"}
	}

	limiter := newSpaceRateLimiter(defaultSpaceRatePeriod, defaultSpaceRateBurst)
	backoffs := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second}
	if strings.TrimSpace(baseURL) != "" {
		// Disable rate wait and shorten backoffs when pointed at a local test server.
		limiter = nil
		backoffs = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond}
	}
	return &RESTClient{
		svc:           svc,
		limiter:       limiter,
		retryBackoffs: backoffs,
	}
}

// validateSpaceResource validates a Google Chat space resource name
// ("spaces/<id>") and rejects traversal, query/fragment injection, or extra
// path segments.
func validateSpaceResource(space string) (string, error) {
	clean := strings.TrimPrefix(strings.TrimSpace(space), "/")
	parts := strings.Split(clean, "/")
	if len(parts) != 2 || parts[0] != "spaces" || !isValidResourceSegment(parts[1]) {
		return "", fmt.Errorf("invalid space resource name %q", space)
	}
	return "spaces/" + url.PathEscape(parts[1]), nil
}

// validateMessageResource validates a Google Chat message resource name
// ("spaces/<spaceID>/messages/<messageID>").
func validateMessageResource(name string) (string, error) {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
	parts := strings.Split(clean, "/")
	if len(parts) != 4 || parts[0] != "spaces" || parts[2] != "messages" ||
		!isValidResourceSegment(parts[1]) || !isValidResourceSegment(parts[3]) {
		return "", fmt.Errorf("invalid message resource name %q", name)
	}
	return "spaces/" + url.PathEscape(parts[1]) + "/messages/" + url.PathEscape(parts[3]), nil
}

// validateAttachmentResource validates a Google Chat attachment resource name
// ("spaces/<spaceID>/messages/<messageID>/attachments/<attachmentID>").
func validateAttachmentResource(name string) (string, error) {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
	parts := strings.Split(clean, "/")
	if len(parts) != 6 || parts[0] != "spaces" || parts[2] != "messages" || parts[4] != "attachments" ||
		!isValidResourceSegment(parts[1]) || !isValidResourceSegment(parts[3]) || !isValidResourceSegment(parts[5]) {
		return "", fmt.Errorf("invalid attachment resource name %q", name)
	}
	return "spaces/" + url.PathEscape(parts[1]) +
		"/messages/" + url.PathEscape(parts[3]) +
		"/attachments/" + url.PathEscape(parts[5]), nil
}

// validateMediaResourceName validates a chat/v1 Media.Download resourceName
// (which uses RFC 6570 {+resourceName} expansion without escaping '/', '..',
// '?', '#', or '%'), rejecting empty segments, traversal, and query/fragment
// injection.
func validateMediaResourceName(resourceName string) (string, error) {
	clean := strings.TrimSpace(resourceName)
	if clean == "" || strings.HasPrefix(clean, "/") || strings.HasSuffix(clean, "/") {
		return "", fmt.Errorf("invalid media resource name %q", resourceName)
	}
	parts := strings.Split(clean, "/")
	for _, seg := range parts {
		if !isValidResourceSegment(seg) {
			return "", fmt.Errorf("invalid media resource name %q", resourceName)
		}
	}
	return clean, nil
}

func spaceKeyFromMessageName(name string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
	parts := strings.Split(clean, "/")
	if len(parts) >= 2 && parts[0] == "spaces" {
		return "spaces/" + parts[1]
	}
	return clean
}

func isValidResourceSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	for _, r := range seg {
		if r <= 0x20 || r == '/' || r == '\\' || r == '?' || r == '#' || r == '%' {
			return false
		}
	}
	return true
}

func isRetryableChatError(err error) bool {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
	}
	return false
}

func (c *RESTClient) doWithRetry(ctx context.Context, spaceKey string, fn func() error) error {
	var lastErr error
	for attempt := 0; attempt <= maxRetryAttempts; attempt++ {
		if err := c.limiter.wait(ctx, spaceKey); err != nil {
			return err
		}
		err := fn()
		if err == nil {
			return nil
		}
		lastErr = err
		if !isRetryableChatError(err) || attempt == maxRetryAttempts {
			return err
		}
		delay := 1 * time.Second
		if attempt < len(c.retryBackoffs) {
			delay = c.retryBackoffs[attempt]
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

// CreateMessage creates a new message in the specified space (e.g. "spaces/AAAA...").
func (c *RESTClient) CreateMessage(ctx context.Context, space string, msg *Message) (*Message, error) {
	if space == "" {
		return nil, fmt.Errorf("create message: space is required")
	}
	if msg == nil {
		return nil, fmt.Errorf("create message: msg is required")
	}
	safeSpace, err := validateSpaceResource(space)
	if err != nil {
		return nil, fmt.Errorf("create message: %w", err)
	}

	sdkMsg := toSDKMessage(msg, false)
	var created *chat.Message
	err = c.doWithRetry(ctx, safeSpace, func() error {
		call := c.svc.Spaces.Messages.Create(safeSpace, sdkMsg).Context(ctx)
		if msg.Thread != nil {
			if msg.Thread.Name != "" {
				call = call.MessageReplyOption("REPLY_MESSAGE_FALLBACK_TO_NEW_THREAD")
			} else if msg.Thread.ThreadKey != "" {
				call = call.ThreadKey(msg.Thread.ThreadKey).MessageReplyOption("REPLY_MESSAGE_FALLBACK_TO_NEW_THREAD")
			}
		}
		var callErr error
		created, callErr = call.Do()
		return callErr
	})
	if err != nil {
		return nil, fmt.Errorf("chat api create message: %w", err)
	}
	return fromSDKMessage(created), nil
}

// PatchMessage updates an existing message specified by name (e.g. "spaces/AAAA/messages/BBBB").
// When updateMask includes "cardsV2" and msg.CardsV2 is empty, ForceSendFields
// is set so the Google Chat API clears stale interactive buttons cleanly.
func (c *RESTClient) PatchMessage(ctx context.Context, name string, msg *Message, updateMask string) (*Message, error) {
	if name == "" {
		return nil, fmt.Errorf("patch message: name is required")
	}
	if msg == nil {
		return nil, fmt.Errorf("patch message: msg is required")
	}
	safeName, err := validateMessageResource(name)
	if err != nil {
		return nil, fmt.Errorf("patch message: %w", err)
	}

	clearCards := len(msg.CardsV2) == 0 && maskIncludesField(updateMask, "cardsV2")
	sdkMsg := toSDKMessage(msg, clearCards)
	var updated *chat.Message
	err = c.doWithRetry(ctx, spaceKeyFromMessageName(safeName), func() error {
		call := c.svc.Spaces.Messages.Patch(safeName, sdkMsg).Context(ctx)
		if updateMask != "" {
			call = call.UpdateMask(updateMask)
		}
		var callErr error
		updated, callErr = call.Do()
		return callErr
	})
	if err != nil {
		return nil, fmt.Errorf("chat api patch message: %w", err)
	}
	return fromSDKMessage(updated), nil
}

// DeleteMessage deletes a message specified by name.
func (c *RESTClient) DeleteMessage(ctx context.Context, name string) error {
	if name == "" {
		return fmt.Errorf("delete message: name is required")
	}
	safeName, err := validateMessageResource(name)
	if err != nil {
		return fmt.Errorf("delete message: %w", err)
	}

	err = c.doWithRetry(ctx, spaceKeyFromMessageName(safeName), func() error {
		_, callErr := c.svc.Spaces.Messages.Delete(safeName).Context(ctx).Do()
		return callErr
	})
	if err != nil {
		return fmt.Errorf("chat api delete message: %w", err)
	}
	return nil
}

// DownloadAttachment downloads a user-uploaded attachment via chat/v1 Media.Download.
// When resourceName is empty, attachmentName is resolved first via Spaces.Messages.Attachments.Get.
func (c *RESTClient) DownloadAttachment(
	ctx context.Context,
	attachmentName, resourceName string,
	maxBytes int64,
) ([]byte, string, error) {
	if maxBytes <= 0 {
		maxBytes = maxChatResponseBytes
	}
	resName := strings.TrimSpace(resourceName)
	spaceKey := "media"
	if attachmentName != "" {
		spaceKey = spaceKeyFromMessageName(attachmentName)
	}
	contentType := ""
	if resName == "" {
		safeAtt, err := validateAttachmentResource(attachmentName)
		if err != nil {
			return nil, "", fmt.Errorf("download attachment: %w", err)
		}
		var att *chat.Attachment
		if err := c.doWithRetry(ctx, spaceKey, func() error {
			var callErr error
			att, callErr = c.svc.Spaces.Messages.Attachments.Get(safeAtt).Context(ctx).Do()
			return callErr
		}); err != nil {
			return nil, "", fmt.Errorf("get attachment metadata: %w", err)
		}
		if att == nil || att.AttachmentDataRef == nil || strings.TrimSpace(att.AttachmentDataRef.ResourceName) == "" {
			return nil, "", fmt.Errorf("attachment %q has no downloadable resourceName", attachmentName)
		}
		resName = strings.TrimSpace(att.AttachmentDataRef.ResourceName)
		contentType = strings.TrimSpace(att.ContentType)
	}

	safeRes, err := validateMediaResourceName(resName)
	if err != nil {
		return nil, "", fmt.Errorf("download attachment: %w", err)
	}

	var (
		data            []byte
		respContentType string
	)
	if err := c.doWithRetry(ctx, spaceKey, func() error {
		resp, dlErr := c.svc.Media.Download(safeRes).Context(ctx).Download()
		if dlErr != nil {
			return dlErr
		}
		defer func() { _ = resp.Body.Close() }()
		respContentType = strings.TrimSpace(resp.Header.Get("Content-Type"))
		var readErr error
		data, readErr = io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
		return readErr
	}); err != nil {
		return nil, "", fmt.Errorf("download media: %w", err)
	}

	if contentType == "" {
		contentType = respContentType
	}
	if semi := strings.IndexByte(contentType, ';'); semi >= 0 {
		contentType = strings.TrimSpace(contentType[:semi])
	}
	if int64(len(data)) > maxBytes {
		return nil, "", fmt.Errorf("attachment exceeds maximum size of %d bytes", maxBytes)
	}
	return data, contentType, nil
}

func maskIncludesField(mask, field string) bool {
	for _, part := range strings.Split(mask, ",") {
		if strings.EqualFold(strings.TrimSpace(part), field) {
			return true
		}
	}
	return false
}

func toSDKMessage(msg *Message, forceClearCards bool) *chat.Message {
	if msg == nil {
		return nil
	}
	out := &chat.Message{
		Name: msg.Name,
		Text: msg.Text,
	}
	if msg.Thread != nil {
		out.Thread = &chat.Thread{
			Name:      msg.Thread.Name,
			ThreadKey: msg.Thread.ThreadKey,
		}
	}
	if len(msg.CardsV2) > 0 {
		out.CardsV2 = make([]*chat.CardWithId, 0, len(msg.CardsV2))
		for _, c := range msg.CardsV2 {
			out.CardsV2 = append(out.CardsV2, toSDKCardWithID(c))
		}
	} else if forceClearCards {
		out.CardsV2 = []*chat.CardWithId{}
		out.ForceSendFields = append(out.ForceSendFields, "CardsV2")
	}
	return out
}

func toSDKCardWithID(c CardV2) *chat.CardWithId {
	out := &chat.CardWithId{CardId: c.CardID}
	if c.Card == nil {
		return out
	}
	card := &chat.GoogleAppsCardV1Card{}
	if c.Card.Header != nil {
		card.Header = &chat.GoogleAppsCardV1CardHeader{
			Title:     c.Card.Header.Title,
			Subtitle:  c.Card.Header.Subtitle,
			ImageUrl:  c.Card.Header.ImageURL,
			ImageType: c.Card.Header.ImageType,
		}
	}
	for _, sec := range c.Card.Sections {
		sdkSec := &chat.GoogleAppsCardV1Section{
			Header:      sec.Header,
			Collapsible: sec.Collapsible,
		}
		for _, w := range sec.Widgets {
			sdkW := &chat.GoogleAppsCardV1Widget{}
			if w.TextParagraph != nil {
				sdkW.TextParagraph = &chat.GoogleAppsCardV1TextParagraph{Text: w.TextParagraph.Text}
			}
			if w.DecoratedText != nil {
				dt := &chat.GoogleAppsCardV1DecoratedText{
					TopLabel:    w.DecoratedText.TopLabel,
					Text:        w.DecoratedText.Text,
					BottomLabel: w.DecoratedText.BottomLabel,
				}
				if w.DecoratedText.StartIcon != nil {
					dt.StartIcon = &chat.GoogleAppsCardV1Icon{
						KnownIcon: w.DecoratedText.StartIcon.KnownIcon,
						IconUrl:   w.DecoratedText.StartIcon.IconURL,
					}
				}
				sdkW.DecoratedText = dt
			}
			if w.Divider != nil {
				sdkW.Divider = &chat.GoogleAppsCardV1Divider{}
			}
			if w.ButtonList != nil && len(w.ButtonList.Buttons) > 0 {
				bl := &chat.GoogleAppsCardV1ButtonList{
					Buttons: make([]*chat.GoogleAppsCardV1Button, 0, len(w.ButtonList.Buttons)),
				}
				for _, b := range w.ButtonList.Buttons {
					sdkB := &chat.GoogleAppsCardV1Button{
						Text:     b.Text,
						Disabled: b.Disabled,
						Type:     b.Type,
					}
					if b.Icon != nil {
						sdkB.Icon = &chat.GoogleAppsCardV1Icon{
							KnownIcon: b.Icon.KnownIcon,
							IconUrl:   b.Icon.IconURL,
						}
					}
					if b.OnClick != nil {
						oc := &chat.GoogleAppsCardV1OnClick{}
						if b.OnClick.Action != nil {
							act := &chat.GoogleAppsCardV1Action{
								Function: b.OnClick.Action.Function,
							}
							for _, p := range b.OnClick.Action.Parameters {
								act.Parameters = append(act.Parameters, &chat.GoogleAppsCardV1ActionParameter{
									Key:   p.Key,
									Value: p.Value,
								})
							}
							oc.Action = act
						}
						if b.OnClick.OpenLink != nil {
							oc.OpenLink = &chat.GoogleAppsCardV1OpenLink{Url: b.OnClick.OpenLink.URL}
						}
						sdkB.OnClick = oc
					}
					bl.Buttons = append(bl.Buttons, sdkB)
				}
				sdkW.ButtonList = bl
			}
			if sdkW.TextParagraph == nil && sdkW.DecoratedText == nil && sdkW.Divider == nil && sdkW.ButtonList == nil {
				continue
			}
			sdkSec.Widgets = append(sdkSec.Widgets, sdkW)
		}
		if len(sdkSec.Widgets) == 0 {
			if strings.TrimSpace(sdkSec.Header) == "" {
				continue
			}
			sdkSec.Widgets = append(sdkSec.Widgets, &chat.GoogleAppsCardV1Widget{
				TextParagraph: &chat.GoogleAppsCardV1TextParagraph{Text: "Reply in chat to respond."},
			})
		}
		card.Sections = append(card.Sections, sdkSec)
	}
	out.Card = card
	return out
}

func fromSDKMessage(m *chat.Message) *Message {
	if m == nil {
		return nil
	}
	out := &Message{
		Name:         m.Name,
		Text:         m.Text,
		ArgumentText: m.ArgumentText,
	}
	if m.Space != nil {
		out.Space = &Space{
			Name:            m.Space.Name,
			Type:            m.Space.Type,
			SpaceType:       m.Space.SpaceType,
			SingleUserBotDm: m.Space.SingleUserBotDm,
			DisplayName:     m.Space.DisplayName,
		}
	}
	if m.Thread != nil {
		out.Thread = &Thread{
			Name:      m.Thread.Name,
			ThreadKey: m.Thread.ThreadKey,
		}
	}
	if m.Sender != nil {
		out.Sender = &User{
			Name:        m.Sender.Name,
			DisplayName: m.Sender.DisplayName,
			Type:        m.Sender.Type,
		}
	}
	return out
}

// FakeClient is a thread-safe mock implementation of Client for testing.
type FakeClient struct {
	mu           sync.Mutex
	seq          uint64
	Messages     map[string]*Message
	Created      []*Message
	Patched      []*Message
	PatchMasks   []string
	Deleted      []string
	Attachments  map[string]FakeAttachment
	CreateErr    error
	PatchErr     error
	DeleteErr    error
	DownloadErr  error
	OnCreateFunc func(space string, msg *Message) (*Message, error)
}

// FakeAttachment stores simulated attachment bytes and MIME type for FakeClient.
type FakeAttachment struct {
	Data        []byte
	ContentType string
}

// NewFakeClient returns an empty FakeClient.
func NewFakeClient() *FakeClient {
	return &FakeClient{
		Messages:    make(map[string]*Message),
		Attachments: make(map[string]FakeAttachment),
	}
}

// CreateMessage stores and returns a simulated message.
func (f *FakeClient) CreateMessage(ctx context.Context, space string, msg *Message) (*Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.CreateErr != nil {
		return nil, f.CreateErr
	}
	if f.OnCreateFunc != nil {
		return f.OnCreateFunc(space, msg)
	}

	id := atomic.AddUint64(&f.seq, 1)
	name := fmt.Sprintf("%s/messages/msg-%d", space, id)

	clone := *msg
	clone.Name = name
	clone.Space = &Space{Name: space}
	if clone.Thread == nil {
		clone.Thread = &Thread{Name: fmt.Sprintf("%s/threads/thread-%d", space, id)}
	}

	f.Messages[name] = &clone
	f.Created = append(f.Created, &clone)
	return &clone, nil
}

// PatchMessage updates a message in memory.
func (f *FakeClient) PatchMessage(ctx context.Context, name string, msg *Message, updateMask string) (*Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.PatchErr != nil {
		return nil, f.PatchErr
	}

	existing, ok := f.Messages[name]
	if !ok {
		existing = &Message{Name: name}
	}

	clone := *existing
	if msg.Text != "" || maskIncludesField(updateMask, "text") {
		clone.Text = msg.Text
	}
	if len(msg.CardsV2) > 0 {
		clone.CardsV2 = msg.CardsV2
	} else if maskIncludesField(updateMask, "cardsV2") {
		clone.CardsV2 = nil
	}

	f.Messages[name] = &clone
	f.Patched = append(f.Patched, &clone)
	f.PatchMasks = append(f.PatchMasks, updateMask)
	return &clone, nil
}

// DeleteMessage marks a message as deleted in memory.
func (f *FakeClient) DeleteMessage(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.DeleteErr != nil {
		return f.DeleteErr
	}
	delete(f.Messages, name)
	f.Deleted = append(f.Deleted, name)
	return nil
}

// DownloadAttachment returns simulated attachment data from FakeClient.Attachments.
func (f *FakeClient) DownloadAttachment(ctx context.Context, attachmentName, resourceName string, maxBytes int64) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.DownloadErr != nil {
		return nil, "", f.DownloadErr
	}
	key := resourceName
	if key == "" {
		key = attachmentName
	}
	att, ok := f.Attachments[key]
	if !ok && attachmentName != "" {
		att, ok = f.Attachments[attachmentName]
	}
	if !ok {
		return nil, "", fmt.Errorf("attachment %q not found", key)
	}
	if maxBytes > 0 && int64(len(att.Data)) > maxBytes {
		return nil, "", fmt.Errorf("attachment exceeds maximum size of %d bytes", maxBytes)
	}
	return append([]byte(nil), att.Data...), att.ContentType, nil
}

// GetMessage retrieves a message from memory.
func (f *FakeClient) GetMessage(name string) *Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Messages[name]
}

// CreatedMessages returns a copy of created messages.
func (f *FakeClient) CreatedMessages() []*Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*Message(nil), f.Created...)
}

// DeletedMessages returns a copy of deleted message names.
func (f *FakeClient) DeletedMessages() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.Deleted...)
}

// PatchedMessages returns a copy of patched messages.
func (f *FakeClient) PatchedMessages() []*Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*Message(nil), f.Patched...)
}

// PatchUpdateMasks returns a copy of updateMask values passed to PatchMessage.
func (f *FakeClient) PatchUpdateMasks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.PatchMasks...)
}
