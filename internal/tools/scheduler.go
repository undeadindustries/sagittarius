package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/diff"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/web"
)

// MaxToolRounds is the default maximum number of tool-call/response cycles per
// agent turn. It can be overridden via sagittarius.maxToolRounds in
// settings.json (0 = no cap). 100 matches gemini-cli's default; 10 was too low
// for real agentic tasks that write multiple files.
const MaxToolRounds = 100

// Scheduler executes tool calls from the agent loop.
type Scheduler struct {
	registry    *Registry
	policy      Policy
	interactive bool
	mode        func() modes.Mode
	workspace   *Workspace
	enforce     bool
	snapshotter Snapshotter
	// readOnlyPolicy, when non-nil and returning > PolicyNone, forces read-only tool gating
	// regardless of the active interaction mode (grill mode while
	// interrogating uses PolicyStrict; inspection gate uses PolicyInspect). ask_user is always exempt so the interrogation itself
	// can proceed.
	readOnlyPolicy func() ReadOnlyPolicy

	// lease, when non-nil, bounds every file mutation this scheduler executes
	// to the paths a coding subagent declared. nil means unleased (the parent).
	lease *WriteLease
	// agentID identifies this scheduler's agent to the shared file-state
	// registry. Empty disables read/write tracking for it.
	agentID string
	// fileState is shared with sibling schedulers so a write by one agent can
	// be seen as staleness by another. nil-safe.
	fileState *FileStateRegistry
	// subagentConcurrency, when non-nil, is read at batch time for the
	// subagent fan-out cap so a /settings change applies without a rebuild.
	// A non-positive reading falls back to DefaultMaxConcurrentSubagents.
	subagentConcurrency func() int

	// batchFinalizer runs once per batch after all subagent siblings settle
	// (batch review, AD-153). Nil means no finalization.
	batchFinalizer func(ctx context.Context, batch []SubagentBatchItem, emit func(ui.StreamEvent)) error

	// subagentCancelRegistry publishes each subagent call's cancel function
	// for the child's lifetime (per-child cancel, AD-154). Nil disables it.
	subagentCancelRegistry func(callID string, cancel context.CancelCauseFunc) (unregister func())

	// subagentDenialObserver records pre-launch subagent batch gate denials
	// (lease_conflict, contract_conflict, prompt_placeholder) for trajectory
	// telemetry. Nil disables observation.
	subagentDenialObserver SubagentDenialObserver

	// shellStdinRegistry publishes an in-flight interactive shell tool's PTYStdin
	// handle so the UI can route keystrokes into it. Nil disables it.
	shellStdinRegistry func(callID string, stdin *PTYStdin) (unregister func())

	// sessionGrants records tools the user approved "for this session" so later
	// invocations of the same tool skip confirmation. Guarded by mu.
	mu            sync.Mutex
	sessionGrants map[string]bool
	grantRecorder func(string)

	beforeHook BeforeToolHookFunc
	afterHook  AfterToolHookFunc

	// autoDenyConfirmReason, when non-empty, allows read-only built-ins,
	// read-only MCP tools, and VerdictReadOnly shell commands without prompting,
	// and immediately denies any other confirmation-requiring tool call with
	// this reason instead of waiting on an interactive approval prompt.
	autoDenyConfirmReason string
}

// Canonical reason codes reported by SubagentDenialObserver and subagent
// attempt gates in session/ATIF telemetry.
const (
	SubagentDenialLeaseConflict     = "lease_conflict"
	SubagentDenialContractConflict  = "contract_conflict"
	SubagentDenialPromptPlaceholder = "prompt_placeholder"
	SubagentDenialMaxAttempts       = "max_attempts"
)

// SubagentDenialObserver is notified once per rejected subagent batch when a
// pre-launch gate (overlapping leases, missing/mismatched contract, or
// placeholder prompt) denies the batch before any child starts.
type SubagentDenialObserver func(call provider.ToolCall, reasonCode, detail string)

// WithSubagentDenialObserver installs an observer for pre-launch subagent batch
// denials so session transcripts and ATIF analyzers can distinguish gate
// failures without scraping error prose.
func WithSubagentDenialObserver(fn SubagentDenialObserver) SchedulerOption {
	return func(s *Scheduler) {
		s.subagentDenialObserver = fn
	}
}

// BeforeToolHookFunc is called before executing a tool.
type BeforeToolHookFunc func(ctx context.Context, toolName string, args map[string]any) (modifiedArgs map[string]any, deny bool, reason string, err error)

// AfterToolHookFunc is called after executing a tool.
type AfterToolHookFunc func(ctx context.Context, toolName string, args map[string]any, result map[string]any)

// WithHooks installs lifecycle hook callbacks for BeforeTool and AfterTool.
func WithHooks(before BeforeToolHookFunc, after AfterToolHookFunc) SchedulerOption {
	return func(s *Scheduler) {
		s.beforeHook = before
		s.afterHook = after
	}
}

// SchedulerOption configures optional Scheduler behavior.
type SchedulerOption func(*Scheduler)

// WithSessionGrants pre-populates tools already approved for the session.
func WithSessionGrants(grants []string) SchedulerOption {
	return func(s *Scheduler) {
		if s.sessionGrants == nil {
			s.sessionGrants = make(map[string]bool)
		}
		for _, g := range grants {
			s.sessionGrants[canonicalToolName(g)] = true
		}
	}
}

// WithSessionGrantRecorder registers a callback invoked when a tool is approved
// for the session.
func WithSessionGrantRecorder(cb func(string)) SchedulerOption {
	return func(s *Scheduler) { s.grantRecorder = cb }
}

// WithProjectBoundary enables out-of-project mutation blocking (file writes and
// the shell heuristic). The protected-snapshot-path guard applies regardless.
func WithProjectBoundary(enforce bool) SchedulerOption {
	return func(s *Scheduler) { s.enforce = enforce }
}

// WithSnapshotter installs the snapshot hook fired around write_file. A nil
// snapshotter leaves snapshotting disabled.
func WithSnapshotter(snap Snapshotter) SchedulerOption {
	return func(s *Scheduler) { s.snapshotter = snap }
}

// WithReadOnlyPolicy installs a signal that, while greater than PolicyNone, forces read-only tool
// gating regardless of the active interaction mode (used by grill mode and inspection gate).
func WithReadOnlyPolicy(fn func() ReadOnlyPolicy) SchedulerOption {
	return func(s *Scheduler) { s.readOnlyPolicy = fn }
}

// WithWriteLease bounds every file mutation to the leased paths. Installing a
// lease also denies tools whose writes cannot be bounded by a path (MCP tools,
// save_memory), because an unbounded write is exactly what the lease exists to
// prevent.
func WithWriteLease(lease WriteLease) SchedulerOption {
	return func(s *Scheduler) { s.lease = &lease }
}

// WithAgentID labels this scheduler's agent in the shared file-state registry.
func WithAgentID(id string) SchedulerOption {
	return func(s *Scheduler) { s.agentID = id }
}

// WithFileState shares a file-state registry across parent and children so
// concurrent reads and writes to the same path are visible to each other.
func WithFileState(reg *FileStateRegistry) SchedulerOption {
	return func(s *Scheduler) { s.fileState = reg }
}

// WithSubagentConcurrency installs a live reader for the subagent fan-out cap
// (sagittarius.subagents.maxConcurrent, 1 = serial). Execute reads it at batch
// time so a /settings change applies to the very next batch with no Runner or
// registry rebuild (the AD-081 live-resolution pattern).
func WithSubagentConcurrency(fn func() int) SchedulerOption {
	return func(s *Scheduler) { s.subagentConcurrency = fn }
}

// ErrSubagentCanceledByUser is the cancel cause when one subagent is stopped
// from the UI (AD-154). Tools distinguish it from a turn cancel via
// context.Cause so a user-canceled child can return a partial hand-off
// instead of an error.
var ErrSubagentCanceledByUser = errors.New("subagent canceled by user")

// WithSubagentCancelRegistry installs the hook Execute uses to publish each
// subagent call's cancel function while the child runs. The registry returns
// an unregister func, called when the call settles. Nil means no per-child
// cancel (children share the batch context, the pre-AD-154 behavior).
func WithSubagentCancelRegistry(fn func(callID string, cancel context.CancelCauseFunc) (unregister func())) SchedulerOption {
	return func(s *Scheduler) { s.subagentCancelRegistry = fn }
}

// WithShellStdinRegistry installs a callback executed when an interactive shell tool
// starts, registering its PTYStdin handle. The registry returns an unregister func
// called when the shell tool settles. Nil disables registration.
func WithShellStdinRegistry(fn func(callID string, stdin *PTYStdin) (unregister func())) SchedulerOption {
	return func(s *Scheduler) { s.shellStdinRegistry = fn }
}

// SubagentBatchItem pairs a code_task call with its response slot for the
// batch finalizer. The finalizer may amend Response in place (e.g. attach a
// batch_review result); it must never change the slot's CallID, or the
// tool-call/response pairing the wire formats rely on (AD-052) breaks.
type SubagentBatchItem struct {
	Call     provider.ToolCall
	Response *provider.FunctionResponse
}

// WithSubagentBatchFinalizer installs a hook Execute runs once per batch after
// all subagent siblings have settled. It receives only the code_task slots.
// The scheduler stays free of agent-package imports: the hook is a plain
// function value, like WithSubagentConcurrency.
func WithSubagentBatchFinalizer(fn func(ctx context.Context, batch []SubagentBatchItem, emit func(ui.StreamEvent)) error) SchedulerOption {
	return func(s *Scheduler) { s.batchFinalizer = fn }
}

// WithAutoDenyConfirmations enables non-interactive read-only approval mode:
// read-only built-ins, read-only MCP tools, and VerdictReadOnly shell commands
// run without confirmation, while any other call that would require
// confirmation is immediately denied with reason.
func WithAutoDenyConfirmations(reason string) SchedulerOption {
	return func(s *Scheduler) { s.autoDenyConfirmReason = reason }
}

// NewScheduler constructs a scheduler for the given registry and policy.
// When interactive is false (headless), confirmations are auto-approved or denied per policy.
// mode and workspace enable interaction-mode tool restrictions (plan/ask read-only gates).
func NewScheduler(
	registry *Registry,
	policy Policy,
	interactive bool,
	mode func() modes.Mode,
	workspace *Workspace,
	opts ...SchedulerOption,
) *Scheduler {
	s := &Scheduler{
		registry:    registry,
		policy:      policy,
		interactive: interactive,
		mode:        mode,
		workspace:   workspace,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// subagentConcurrencyLimit resolves the fan-out cap at batch time. A missing
// or non-positive reading means the default; there is deliberately no upper
// clamp here — the settings layer validates the 1-16 range on load and the
// resolver defends against out-of-range values at read time.
func (s *Scheduler) subagentConcurrencyLimit() int {
	if s != nil && s.subagentConcurrency != nil {
		if n := s.subagentConcurrency(); n >= 1 {
			return n
		}
	}
	return config.DefaultSubagentMaxConcurrent
}

// Execute runs tool calls and returns function responses plus UI events.
func (s *Scheduler) Execute(
	ctx context.Context,
	calls []provider.ToolCall,
	emit func(ui.StreamEvent),
) ([]provider.FunctionResponse, error) {
	responses := make([]provider.FunctionResponse, len(calls))

	// Two coding subagents that claim the same path would race each other's
	// writes, so the whole batch is refused before any child is launched.
	// Parallel coders must also carry one identical design contract: siblings
	// cannot see each other's work, so a decision that crosses a file boundary
	// has to arrive as the same text in every charter.
	conflictCode := ""
	conflict := leaseConflict(calls)
	if conflict != "" {
		conflictCode = SubagentDenialLeaseConflict
	} else if conflict = contractConflict(calls); conflict != "" {
		conflictCode = SubagentDenialContractConflict
	}
	// A delegation prompt that is a placeholder or carries an unexpanded
	// template marker can only waste tokens: the child cannot resolve it.
	// Deny the whole batch before any child launches (AD-154).
	promptProblem := delegationPromptProblem(calls)

	var eg errgroup.Group
	eg.SetLimit(s.subagentConcurrencyLimit())

	// approvalTimedOut is shared by every call in this batch, parallel
	// subagents and sequential tools alike. Once any approval prompt times
	// out the user is away, so the remaining calls fail fast with
	// ErrCodeApprovalTimeout instead of each waiting out its own prompt.
	var approvalTimedOut atomic.Bool
	recordedDenialCode := ""

	for i, call := range calls {
		i, call := i, call
		if !IsSubagentTool(call.Name) {
			continue
		}
		deny := promptProblem
		denyCode := ""
		if deny != "" {
			denyCode = SubagentDenialPromptPlaceholder
		} else if conflict != "" && canonicalToolName(call.Name) == CodeTaskToolName {
			deny = conflict
			denyCode = conflictCode
		}
		if deny != "" {
			if s.subagentDenialObserver != nil && recordedDenialCode != denyCode {
				recordedDenialCode = denyCode
				s.subagentDenialObserver(call, denyCode, deny)
			}
			emit(ui.StreamEvent{
				Type: ui.StreamToolResult, ToolName: call.Name, ToolCallID: call.ID,
				Text: deny, IsError: true,
			})
			responses[i] = *errorResponse(call, ErrCodeInvalidArgs, deny)
			continue
		}
		eg.Go(func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			// Each subagent gets its own cancel scope so the TUI can stop one
			// child without cancelling its siblings or the parent's turn
			// (AD-154). The cause distinguishes a user-cancel from a turn
			// cancel: context.Cause(childCtx) is ErrSubagentCanceledByUser only
			// when CancelSubagent fired.
			callCtx := ctx
			if s.subagentCancelRegistry != nil {
				var cancel context.CancelCauseFunc
				callCtx, cancel = context.WithCancelCause(ctx)
				unregister := s.subagentCancelRegistry(call.ID, cancel)
				defer cancel(nil)
				if unregister != nil {
					defer unregister()
				}
			}
			resp, err := s.executeOne(callCtx, call, emit, &approvalTimedOut)
			if resp != nil {
				responses[i] = *resp
			}
			if err != nil {
				// A child that dies must not throw away the work its siblings
				// already committed to disk. Record the failure in that child's
				// own slot and let the rest of the batch finish. Parent-turn
				// cancellation is different: nothing is running any more, so
				// it propagates immediately and halts the batch.
				if ctx.Err() != nil {
					return err
				}
				if resp == nil {
					emit(ui.StreamEvent{
						Type: ui.StreamToolResult, ToolName: call.Name, ToolCallID: call.ID,
						Text: err.Error(), IsError: true,
					})
					responses[i] = *errorResponseFromErr(call, err)
				}
				return nil
			}
			return nil
		})
	}

	if err := eg.Wait(); err != nil {
		return filterValidResponses(responses), err
	}

	// The batch finalizer (batch review, AD-153) runs after every subagent
	// sibling has settled and before any same-turn non-subagent calls, so it
	// sees the complete set of code_task outcomes. It amends the existing
	// response slots in place — tool-call/response pairing (count and ids)
	// never changes. A finalizer error is logged, never fatal to the batch;
	// only cancellation propagates.
	if s.batchFinalizer != nil {
		var batch []SubagentBatchItem
		for i, call := range calls {
			if canonicalToolName(call.Name) != CodeTaskToolName {
				continue
			}
			batch = append(batch, SubagentBatchItem{Call: call, Response: &responses[i]})
		}
		if len(batch) > 0 {
			if err := s.batchFinalizer(ctx, batch, emit); err != nil {
				if ctx.Err() != nil {
					return filterValidResponses(responses), err
				}
				slog.Warn("subagent batch finalizer failed", "error", err)
			}
		}
	}

	for i, call := range calls {
		if IsSubagentTool(call.Name) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return filterValidResponses(responses), err
		}
		resp, err := s.executeOne(ctx, call, emit, &approvalTimedOut)
		if resp != nil {
			responses[i] = *resp
		}
		if err != nil {
			return filterValidResponses(responses), err
		}
	}

	return filterValidResponses(responses), nil
}

// leaseConflict reports the first pair of code_task calls in a batch whose
// declared write paths could name the same file, as a model-facing message.
// A lease that will not parse is skipped: the tool itself reports that, with a
// better error than this function could produce.
func leaseConflict(calls []provider.ToolCall) string {
	type claim struct {
		label string
		lease WriteLease
	}
	var claims []claim
	for _, call := range calls {
		if canonicalToolName(call.Name) != CodeTaskToolName {
			continue
		}
		args := NormalizeToolArgs(call.Name, call.Args)
		lease, err := ParseWriteLease(args[CodeTaskParamWritePaths])
		if err != nil {
			continue
		}
		label, _ := args[TaskParamDescription].(string)
		if label == "" {
			label = call.ID
		}
		claims = append(claims, claim{label: label, lease: lease})
	}
	for i := range claims {
		for j := i + 1; j < len(claims); j++ {
			pair, overlaps := LeasesOverlap(claims[i].lease, claims[j].lease)
			if !overlaps {
				continue
			}
			return fmt.Sprintf(
				"overlapping write leases: %q and %q both claim %s. "+
					"Subagents run in parallel, so no two may write the same path. "+
					"Split the work so each lease is disjoint, or run them in separate turns.",
				claims[i].label, claims[j].label, pair)
		}
	}
	return ""
}

// contractConflict enforces the shared-contract rule for parallel coding
// subagents: with two or more code_task calls in one turn, every call must
// carry a contract and all contracts must match after whitespace
// normalization. Siblings cannot see each other's work, so a decision that
// crosses a file boundary has to arrive as the same text in every charter.
func contractConflict(calls []provider.ToolCall) string {
	type claim struct {
		label    string
		contract string
	}
	var claims []claim
	for _, call := range calls {
		if canonicalToolName(call.Name) != CodeTaskToolName {
			continue
		}
		args := NormalizeToolArgs(call.Name, call.Args)
		label, _ := args[TaskParamDescription].(string)
		if label == "" {
			label = call.ID
		}
		contract, _ := args[CodeTaskParamContract].(string)
		claims = append(claims, claim{label: label, contract: normalizeContract(contract)})
	}
	if len(claims) < 2 {
		return ""
	}
	for _, c := range claims {
		if c.contract == "" {
			return fmt.Sprintf(
				"missing shared design contract: %q has none. "+
					"Parallel coding subagents cannot see each other's work, so decisions that cross "+
					"file boundaries (data representations, validation boundaries, interfaces, naming) "+
					"must be stated once and passed to every sibling. Add the same contract to each code_task call.",
				c.label)
		}
	}
	for _, c := range claims[1:] {
		if c.contract != claims[0].contract {
			return fmt.Sprintf(
				"mismatched shared design contracts: %q and %q differ. "+
					"Every code_task call in one turn must carry the identical contract text, "+
					"so all siblings implement against the same decisions.",
				claims[0].label, c.label)
		}
	}
	return ""
}

// normalizeContract collapses all whitespace runs so two contracts that differ
// only in line wrapping still count as identical.
func normalizeContract(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// delegationPromptProblem rejects delegation prompts that cannot produce
// useful work: bare placeholders ("todo", "task 2") and unexpanded template
// markers ("Implement {module_name}", "write to <file name>"). Borrowed from
// Hermes' delegate_task gate with two deliberate differences: no minimum
// length (our contract gate already forces substance in a parallel batch), and
// fenced code blocks / inline code spans are stripped first, because coding
// prompts legitimately contain f-string placeholders and generics as literal
// code, which Hermes' raw match denies. It checks the prompt and the contract
// of every subagent call, single calls included — a placeholder is broken
// regardless of batch size.
func delegationPromptProblem(calls []provider.ToolCall) string {
	for _, call := range calls {
		if !IsSubagentTool(call.Name) {
			continue
		}
		args := NormalizeToolArgs(call.Name, call.Args)
		label, _ := args[TaskParamDescription].(string)
		if label == "" {
			label = call.ID
		}
		for _, key := range []string{TaskParamPrompt, CodeTaskParamContract} {
			text, _ := args[key].(string)
			if text == "" {
				continue
			}
			if problem := placeholderOrTemplate(text); problem != "" {
				return fmt.Sprintf(
					"delegation prompt problem in %q: %s. "+
						"Substitute the real value before delegating — the subagent cannot resolve "+
						"placeholders. Literal code containing {placeholders} or <markers> is fine inside backticks.",
					label, problem)
			}
		}
	}
	return ""
}

// delegationPlaceholderRE matches a prompt that is nothing but a placeholder.
var delegationPlaceholderRE = regexp.MustCompile(`^(todo|tbd|task\s*\d+)$`)

// delegationTemplateRE matches unexpanded template markers in prose:
//   - multi-word space-separated markers: {module name}, <file path>, <insert schema here>
//   - explicit uppercase placeholder sentinels: {TODO_...}, {TBD_...}, {FIXME_...},
//     {YOUR_...}, {REPLACE_...}, {PLACEHOLDER_...} (and angle-bracket equivalents)
//
// Ordinary {snake_case} / {kebab-case} identifiers (REST route params like
// /api/workflows/{workflow_id}, Python f-strings like http://{host}:{bound_port},
// and /api/todos/{todo_id}) stay legal without backticks.
var delegationTemplateRE = regexp.MustCompile(
	`<[A-Za-z][A-Za-z0-9]*(?: +[A-Za-z0-9]+)+>` +
		`|\{[A-Za-z][A-Za-z0-9]*(?: +[A-Za-z0-9]+)+\}` +
		`|<(?:TODO|TBD|FIXME|YOUR|REPLACE|PLACEHOLDER)(?:[ _-][A-Za-z0-9]+)*>` +
		`|\{(?:TODO|TBD|FIXME|YOUR|REPLACE|PLACEHOLDER)(?:[ _-][A-Za-z0-9]+)*\}`,
)

// inlineCodeSpanRE matches a single-line inline code span.
var inlineCodeSpanRE = regexp.MustCompile("`[^`\n]+`")

func placeholderOrTemplate(text string) string {
	trimmed := strings.TrimSpace(text)
	if delegationPlaceholderRE.MatchString(strings.ToLower(trimmed)) {
		return fmt.Sprintf("the prompt is a bare placeholder (%q)", trimmed)
	}
	if m := delegationTemplateRE.FindString(stripCodeSpans(text)); m != "" {
		return fmt.Sprintf("unexpanded template marker %q", m)
	}
	return ""
}

// stripCodeSpans removes fenced code blocks and inline code spans so the
// template-marker check fires on prose, not on literal code.
func stripCodeSpans(text string) string {
	var b strings.Builder
	inFence := false
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if !inFence {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return inlineCodeSpanRE.ReplaceAllString(b.String(), "")
}

func filterValidResponses(in []provider.FunctionResponse) []provider.FunctionResponse {
	var out []provider.FunctionResponse
	for _, r := range in {
		if r.Name != "" {
			out = append(out, r)
		}
	}
	return out
}

const approvalTimeoutModelMessage = "tool approval prompt timed out with no response from the user — the user did not refuse or disable writes; pause and ask if they are ready to approve before retrying"

// approvalSkippedUserMessage is the UI line for a call short-circuited by an
// earlier approval timeout in the same batch.
const approvalSkippedUserMessage = "approval skipped: earlier approval prompt in this turn timed out"

// executeOne runs one call through the gate pipeline and the tool.
// batchTimedOut is the batch-scoped approval-timeout flag shared with sibling
// calls (it may be nil for a standalone call). It is read before prompting and
// set when this call's prompt, or a prompt the tool raised itself, times out.
func (s *Scheduler) executeOne(
	ctx context.Context,
	call provider.ToolCall,
	emit func(ui.StreamEvent),
	batchTimedOut *atomic.Bool,
) (resp *provider.FunctionResponse, err error) {
	start := time.Now()
	defer func() {
		if resp != nil && resp.Duration == 0 {
			resp.Duration = time.Since(start)
		}
	}()
	name := call.Name
	id := call.ID
	args := call.Args
	if args == nil {
		args = map[string]any{}
	}
	// Rename model-emitted aliases onto the schema keys before anything reads
	// them, so the boundary gate, mode gate, confirm card, hooks, snapshots,
	// and history all see one set of names.
	args = NormalizeToolArgs(name, args)
	if id != "" {
		// The call's map is the one stored in history. Clone before adding
		// the private id so replay does not show the model a fake parameter.
		args = maps.Clone(args)
		args[provider.InternalCallIDArg] = id
	}
	call.Args = args

	emitErr := func(reason string) {
		emit(ui.StreamEvent{Type: ui.StreamToolResult, ToolName: name, ToolCallID: id, Text: reason, IsError: true})
	}

	if msg, bad := toolArgParseError(args); bad {
		emitErr(msg)
		return errorResponse(call, ErrCodeInvalidArgs, msg), nil
	}

	// Look the tool up before the start event so a StartBadger can label the
	// card border (e.g. a subagent's routed provider/model). Unknown tools keep
	// the pre-existing behavior: a card with no badge, then the error result.
	tool, known := s.registry.Lookup(name)
	var badge string
	if known {
		if b, ok := tool.(StartBadger); ok {
			badge = b.StartBadge()
		}
	}

	emit(ui.StreamEvent{Type: ui.StreamToolStart, ToolName: name, ToolCallID: id, Text: FormatToolSummary(name, args), Badge: badge})

	// The lease gate runs on the normalized arguments so an aliased key
	// (AD-113) cannot smuggle a path past it.
	if code, reason, ok := s.leaseAllow(name, args); !ok {
		emitErr(reason)
		return errorResponse(call, code, reason), nil
	}

	// Project-boundary gate runs before the interaction-mode gate so it applies
	// in every mode (the protected-snapshot guard is always active; out-of-root
	// blocking is gated on enforce).
	if allowed, reason := ProjectBoundaryAllow(s.enforce, name, args, s.workspace); !allowed {
		emitErr(reason)
		return errorResponse(call, ErrCodeProjectBoundary, reason), nil
	}

	if allowed, reason := s.interactionModeAllow(name, args); !allowed {
		emitErr(reason)
		return errorResponse(call, ErrCodeModeRestriction, reason), nil
	}

	if !known {
		errText := fmt.Sprintf("unknown tool %q", name)
		emitErr(errText)
		return errorResponse(call, ErrCodeUnknownTool, errText), nil
	}

	if canonicalToolName(name) == WriteFileToolName {
		if err := validateWriteFileArgs(args); err != nil {
			emitErr(err.Error())
			return errorResponse(call, ErrCodeInvalidArgs, err.Error()), nil
		}
	}

	next, code, reason, allowed := s.applyBeforeToolHook(ctx, name, args)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !allowed {
		emitErr(reason)
		return errorResponse(call, code, reason), nil
	}
	args = next
	call.Args = next

	needsConfirm := s.policy.NeedsConfirmation(tool)
	grantKey := tool.Name()
	isEscalation := false
	oneShotOnly := false
	if s.isReadOnlyShellEnforced() && canonicalToolName(name) == ShellToolName {
		if cmd, err := stringArg(args, ShellParamCommand); err == nil {
			verdict, _ := ClassifyShellReadOnly(cmd)
			switch verdict {
			case VerdictReadOnly:
				needsConfirm = false
			case VerdictUnknown:
				// YOLO settles interactive approval prompts in ModePlan/ModeAsk
				// while hard-deny floors (VerdictMutating, non-plan writes) stay
				// enforced. Stricter read-only policies (PolicyShellInspect for
				// headless code_task/batch_fix write-lease enforcement, and
				// PolicyInspect for /readonly on) and autoDenyConfirmReason
				// (e.g. /btw) always escalate VerdictUnknown even under YOLO so
				// unclassifiable shell commands fail closed.
				strictPolicy := s.readOnlyPolicy != nil && shellVerdictEscalates(s.readOnlyPolicy())
				if s.policy.Mode != ApprovalYolo || s.autoDenyConfirmReason != "" || strictPolicy {
					needsConfirm = true
					isEscalation = true
					oneShotOnly = true
					tokens := strings.Fields(cmd)
					if len(tokens) > 0 {
						base := commandBase(tokens[0])
						if base == "sudo" && len(tokens) > 1 {
							base = "sudo " + commandBase(tokens[1])
						}
						grantKey = "escalation:" + base
					}
				}
			}
		}
	}

	if s.autoDenyConfirmReason != "" && autoDenyConfirmReadOnlyAllowed(tool, canonicalToolName(name), args) {
		needsConfirm = false
	}

	if needsConfirm && (oneShotOnly || !s.sessionGranted(grantKey)) {
		if s.autoDenyConfirmReason != "" {
			emitErr(s.autoDenyConfirmReason)
			return errorResponse(call, ErrCodeUserDenied, s.autoDenyConfirmReason), nil
		}
		if batchTimedOut != nil && batchTimedOut.Load() {
			emitErr(approvalSkippedUserMessage)
			return errorResponse(call, ErrCodeApprovalTimeout, approvalTimeoutModelMessage), nil
		}
		decision, err := s.requestApproval(ctx, tool.Name(), grantKey, id, args, emit, isEscalation, oneShotOnly)
		if err != nil {
			return nil, err
		}
		if decision == ui.ConfirmTimeout {
			if batchTimedOut != nil {
				batchTimedOut.Store(true)
			}
			emitErr("approval timed out (no response from user)")
			return errorResponse(call, ErrCodeApprovalTimeout, approvalTimeoutModelMessage), nil
		}
		if decision != ui.ConfirmOnce && decision != ui.ConfirmSession {
			// A non-interactive caller (subagent, headless) never prompted a
			// user, so "user denied" is a lie that sends the model hunting for
			// a workaround. Name the real gate and the way out.
			errText := "user denied tool execution"
			if !s.interactive {
				errText = "tool requires confirmation but this session is non-interactive (subagent or headless); no one can approve it"
				if isEscalation {
					errText = "shell command not recognized as read-only and this session is non-interactive (subagent or headless); no one can approve it. Use read-only tools (read_file, grep_search, run_project_checks) instead of the shell"
				}
			}
			emitErr(errText)
			return errorResponse(call, ErrCodeUserDenied, errText), nil
		}
	}

	// Hold the target path for the whole read-modify-write region so a sibling
	// agent cannot land a write between the diff, the snapshot, and the edit.
	mutAbs := s.mutationTarget(name, args)
	staleBy := ""
	if mutAbs != "" {
		defer s.fileState.LockPath(mutAbs)()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		staleBy, _ = s.fileState.CheckStale(s.agentID, mutAbs)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Compute the mutation diff (before -> after) before the tool mutates the
	// file so the result line can show exactly what changed.
	writeDiff := ""
	if IsFileMutatingTool(name) {
		writeDiff = s.mutationDiff(name, args)
	}

	// Snapshot the prior state of a write target before the tool mutates it.
	snapAbs := s.snapshotTarget(name, args)
	if snapAbs != "" {
		s.snapshotter.CaptureWrite(snapAbs)
	}

	var result map[string]any
	var execErr error

	toolCtx := ctx
	if s.interactive && s.shellStdinRegistry != nil && canonicalToolName(name) == ShellToolName {
		stdin := &PTYStdin{}
		unregister := s.shellStdinRegistry(id, stdin)
		if unregister != nil {
			defer unregister()
		}
		toolCtx = WithPTYStdin(ctx, stdin)
	}
	// Tools that prompt from inside Execute (wait_until) need the same yolo
	// bit and session grants as a scheduler-level confirm. NeedsConfirmation
	// is the wrong signal here: it is also false for tools that simply do
	// not require a prompt, which would skip the tool's own confirm in every
	// mode. Yolo is the only mode that auto-approves.
	gate := NewConfirmGate(
		s.policy.Mode == ApprovalYolo,
		s.sessionGranted,
		s.grantSession,
	)
	if batchTimedOut != nil {
		gate = gate.WithTimedOut(batchTimedOut.Load)
	}
	toolCtx = WithConfirmGate(toolCtx, gate)
	if s.lease != nil {
		toolCtx = WithContextWriteLease(toolCtx, s.lease)
	}

	var toolImages []provider.InlineData
	switch t := tool.(type) {
	case BatchTool:
		var batchImages []provider.InlineData
		result, execErr = t.ExecuteBatch(toolCtx, args, func(nCtx context.Context, nName string, nArgs map[string]any) (map[string]any, error) {
			nRes, nImgs, nErr := s.runNestedMultimodal(nCtx, nName, nArgs)
			if nErr == nil && len(nImgs) > 0 {
				batchImages = append(batchImages, nImgs...)
			}
			return nRes, nErr
		})
		if execErr == nil && len(batchImages) > 0 {
			toolImages = batchImages
		}
	case InteractiveTool:
		wrappedEmit := func(se ui.StreamEvent) {
			if se.ToolCallID == "" {
				se.ToolCallID = id
			}
			if se.ToolName == "" {
				se.ToolName = name
			}
			emit(se)
		}
		result, execErr = t.ExecuteInteractive(toolCtx, args, s.interactive, wrappedEmit)
	case StreamingTool:
		sink := func(text string) {
			emit(ui.StreamEvent{Type: ui.StreamToolOutput, ToolName: name, ToolCallID: id, Text: text})
		}
		result, execErr = t.ExecuteStream(toolCtx, args, sink)
	case MultimodalTool:
		var mmRes ToolResult
		mmRes, execErr = t.ExecuteMultimodal(toolCtx, args)
		result = mmRes.Data
		toolImages = mmRes.Images
	default:
		result, execErr = tool.Execute(toolCtx, args)
	}

	if execErr != nil {
		// A tool that prompts from inside Execute (wait_until) reports an
		// unanswered prompt as ErrCodeApprovalTimeout; that must stop the
		// rest of the batch from prompting just like a scheduler confirm.
		if te, ok := errors.AsType[*ToolError](execErr); ok && te.Code == ErrCodeApprovalTimeout && batchTimedOut != nil {
			batchTimedOut.Store(true)
		}
		emitErr(execErr.Error())
		resp := errorResponseFromErr(call, execErr)
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		return resp, nil
	}

	if snapAbs != "" {
		s.snapshotter.CommitWrite(snapAbs, canonicalToolName(name), id)
	}
	s.recordFileAccess(name, args, mutAbs, staleBy, result)

	validatedImages, uiImages, imageWarnings := validateToolImages(toolImages, result, s.workspace)
	if len(imageWarnings) > 0 {
		if result == nil {
			result = map[string]any{}
		}
		result["image_warnings"] = imageWarnings
	}

	resultText, exitCode, isErr := formatToolResult(name, result, writeDiff)
	if exitCode != nil && result != nil {
		if _, ok := result["exit_code"]; !ok {
			result["exit_code"] = *exitCode
		}
	}
	var changedPaths []string
	if !isErr && mutAbs != "" && s.workspace != nil {
		if rel, rErr := s.workspace.RelativePath(mutAbs); rErr == nil && rel != "" && rel != "." {
			changedPaths = []string{filepath.ToSlash(rel)}
		}
	}
	emit(ui.StreamEvent{
		Type:       ui.StreamToolResult,
		ToolName:   name,
		ToolCallID: id,
		Text:       resultText,
		ExitCode:   exitCode,
		IsError:    isErr,
		Paths:      changedPaths,
		Images:     uiImages,
	})
	if s.afterHook != nil {
		s.afterHook(ctx, name, args, result)
	}
	resp = &provider.FunctionResponse{
		Name:     name,
		CallID:   call.ID,
		Response: result,
		Images:   validatedImages,
	}
	if err := ctx.Err(); err != nil {
		return resp, err
	}
	return resp, nil
}

// snapshotTarget returns the resolved absolute path a write_file call will
// mutate, or "" when snapshotting does not apply (no snapshotter, not a
// write_file, missing/invalid path, or path outside the workspace).
func (s *Scheduler) snapshotTarget(name string, args map[string]any) string {
	if s.snapshotter == nil {
		return ""
	}
	return s.mutationTarget(name, args)
}

// mutationTarget resolves the absolute path a file-mutating call will change,
// or "" when the call does not mutate one resolvable path.
func (s *Scheduler) mutationTarget(name string, args map[string]any) string {
	if s.workspace == nil || !IsFileMutatingTool(name) {
		return ""
	}
	return s.resolveArgPath(args, ParamFilePath)
}

func (s *Scheduler) resolveArgPath(args map[string]any, key string) string {
	if s.workspace == nil {
		return ""
	}
	p, err := stringArg(args, key)
	if err != nil {
		return ""
	}
	abs, err := s.workspace.ResolvePath(p)
	if err != nil {
		return ""
	}
	return abs
}

// leaseAllow enforces a coding subagent's write lease.
//
// Beyond the leased paths themselves it denies tools whose side effects a path
// lease cannot describe. Letting those through would leave the lease as
// decoration: a child could reach any file via an MCP server, or write global
// memory, while its write_file calls stayed dutifully in bounds.
func (s *Scheduler) leaseAllow(name string, args map[string]any) (ErrorCode, string, bool) {
	if s.lease == nil {
		return "", "", true
	}
	c := canonicalToolName(name)
	if !IsFileMutatingTool(c) {
		if strings.HasPrefix(c, "mcp_") {
			// A read-only MCP tool has no writes for the lease to bound, so it
			// is admitted; write-capable MCP tools stay denied. The hint is
			// resolved at connect time from server trust plus the readOnlyTools
			// allowlist (AD-133), so an untrusted server cannot talk its way in.
			if tool, ok := s.registry.Lookup(name); ok && toolIsReadOnly(tool) {
				return "", "", true
			}
			return ErrCodeLeaseDenied, fmt.Sprintf(
				"subagent: MCP tool %q is not available because its effects cannot be bounded by a write lease; report what you need instead", name), false
		}
		if c == SaveMemoryToolName {
			return ErrCodeLeaseDenied, fmt.Sprintf(
				"subagent: tool %q is not available because its effects cannot be bounded by a write lease; report what you need instead", name), false
		}
		if c == ProjectChecksToolName && projectChecksFixRequested(args) {
			return ErrCodeLeaseDenied, "subagent: run_project_checks fix mode is not available because formatter/fix mutations cannot be bounded by a write lease; run check-only (fix=false) or have the parent run checks with fix", false
		}
		return "", "", true
	}
	raw, err := stringArg(args, ParamFilePath)
	if err != nil {
		return ErrCodeInvalidArgs, err.Error(), false
	}
	if s.workspace == nil {
		return ErrCodeLeaseDenied, "write lease: no workspace is configured, so no path can be verified against the lease", false
	}
	// A path that will not resolve inside the workspace is outside the lease by
	// definition; reporting it as a lease denial keeps one message for one rule.
	rel, err := s.workspace.RelativePath(raw)
	if err != nil {
		rel = raw
	}
	if err != nil || !s.lease.Allows(rel) {
		return ErrCodeLeaseDenied, fmt.Sprintf(
			"write lease: %s is outside this subagent's lease (%s). "+
				"Do not work around this — report the change the parent needs to make and stop.",
			rel, s.lease), false
	}
	return "", "", true
}

// recordFileAccess publishes this call's file access to the shared registry and
// attaches a staleness note when a sibling changed the file after this agent
// last read it. Staleness is a warning, not a failure: the write the user
// approved has already happened, and the model can usually reconcile.
func (s *Scheduler) recordFileAccess(name string, args map[string]any, mutAbs, staleBy string, result map[string]any) {
	if mutAbs != "" {
		s.fileState.RecordWrite(s.agentID, mutAbs)
		if staleBy != "" && result != nil {
			result["stale_warning"] = fmt.Sprintf(
				"%s was modified by %s after you last read it; re-read it before making further changes",
				filepath.Base(mutAbs), staleBy)
		}
		return
	}
	if canonicalToolName(name) == ReadFileToolName {
		s.fileState.RecordRead(s.agentID, s.resolveArgPath(args, ParamFilePath))
	}
}

// isReadOnlyShellEnforced reports whether run_shell_command must classify
// commands via ClassifyShellReadOnly (auto-allowing VerdictReadOnly and
// escalating VerdictUnknown as one-shot approvals: always under
// PolicyInspect/PolicyShellInspect or autoDenyConfirmReason — even with
// --yolo — and under ModePlan/ModeAsk whenever approval is not ApprovalYolo).
func (s *Scheduler) isReadOnlyShellEnforced() bool {
	if s.readOnlyPolicy != nil && shellVerdictEscalates(s.readOnlyPolicy()) {
		return true
	}
	if s.mode != nil {
		m := s.mode()
		return m == modes.ModePlan || m == modes.ModeAsk
	}
	return false
}

func (s *Scheduler) requestApproval(
	ctx context.Context,
	toolName string,
	grantKey string,
	callID string,
	args map[string]any,
	emit func(ui.StreamEvent),
	isEscalation bool,
	oneShotOnly bool,
) (ui.ConfirmDecision, error) {
	tool, ok := s.registry.Lookup(toolName)
	if !ok {
		return ui.ConfirmDeny, nil
	}

	if !s.interactive {
		if isEscalation {
			return ui.ConfirmDeny, nil // deny without prompting when headless
		}
		if s.policy.HeadlessApprove(tool) {
			return ui.ConfirmOnce, nil
		}
		return ui.ConfirmDeny, nil
	}

	replyCh := make(chan ui.ConfirmDecision, 1)
	emit(ui.StreamEvent{
		Type:         ui.StreamToolConfirm,
		ToolName:     toolName,
		ToolCallID:   callID,
		Text:         formatConfirmSummary(toolName, args),
		Diff:         s.mutationDiff(toolName, args),
		ConfirmReply: replyCh,
		OneShotOnly:  oneShotOnly,
	})

	select {
	case <-ctx.Done():
		return ui.ConfirmDeny, ctx.Err()
	case decision := <-replyCh:
		if err := ctx.Err(); err != nil {
			return ui.ConfirmDeny, err
		}
		switch decision {
		case ui.ConfirmSession:
			if oneShotOnly {
				// Never record session-wide grants for escalated unverified
				// shell commands in read-only modes.
				return ui.ConfirmOnce, nil
			}
			s.grantSession(grantKey)
			return ui.ConfirmSession, nil
		case ui.ConfirmOnce:
			return ui.ConfirmOnce, nil
		case ui.ConfirmTimeout:
			return ui.ConfirmTimeout, nil
		default:
			return ui.ConfirmDeny, nil
		}
	}
}

// sessionGranted reports whether the user approved this tool "for this session".
func (s *Scheduler) sessionGranted(toolName string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionGrants[canonicalToolName(toolName)]
}

// SessionGrants returns a list of tools granted for this session.
func (s *Scheduler) SessionGrants() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	grants := make([]string, 0, len(s.sessionGrants))
	for g := range s.sessionGrants {
		grants = append(grants, g)
	}
	return grants
}

// grantSession records a session-wide approval for the named tool.
func (s *Scheduler) grantSession(toolName string) {
	s.mu.Lock()
	if s.sessionGrants == nil {
		s.sessionGrants = make(map[string]bool)
	}
	name := canonicalToolName(toolName)
	granted := s.sessionGrants[name]
	s.sessionGrants[name] = true
	cb := s.grantRecorder
	s.mu.Unlock()

	if !granted && cb != nil {
		cb(name)
	}
}

// writeFileDiff returns a git-style unified diff of a write_file call's pending
// change (current on-disk content vs. the new content). It returns "" for
// non-write_file calls, when the workspace is unavailable, or when the change
// is a no-op.
func (s *Scheduler) mutationDiff(name string, args map[string]any) string {
	if s.workspace == nil {
		return ""
	}
	path, err := stringArg(args, ParamFilePath)
	if err != nil {
		return ""
	}

	abs, host, _, _, _, err := s.workspace.ResolveFileIO(path, true)
	if err != nil {
		return ""
	}
	before := ""
	if b, readErr := host.ReadFile(abs); readErr == nil {
		before = string(b)
	}

	var after string
	c := canonicalToolName(name)
	switch c {
	case WriteFileToolName:
		content, err := stringArg(args, WriteFileParamContent)
		if err != nil {
			return ""
		}
		after = content
	case EditToolName:
		oldStr, _ := args[EditParamOldString].(string)
		newStr, _ := args[EditParamNewString].(string)
		replaceAll, _ := args[EditParamReplaceAll].(bool)

		hasCRLF := strings.Contains(before, "\r\n")
		oldStr = normalizeLineEndings(oldStr, hasCRLF)
		newStr = normalizeLineEndings(newStr, hasCRLF)

		match, matchedOld, matchErr := findMatch(before, oldStr, replaceAll)
		if matchErr != nil || !match {
			// If match fails, return empty diff so we don't preview a broken edit
			return ""
		}
		if replaceAll {
			after = strings.ReplaceAll(before, matchedOld, newStr)
		} else {
			after = strings.Replace(before, matchedOld, newStr, 1)
		}
	default:
		return ""
	}

	return diff.UnifiedDiff(before, after, filepath.Base(path))
}

func errorResponse(call provider.ToolCall, code ErrorCode, message string) *provider.FunctionResponse {
	return &provider.FunctionResponse{
		Name:     call.Name,
		CallID:   call.ID,
		Response: (&ToolError{Code: code, Message: message}).ToResponse(),
	}
}

func errorResponseFromErr(call provider.ToolCall, err error) *provider.FunctionResponse {
	if te, ok := errors.AsType[*ToolError](err); ok {
		return &provider.FunctionResponse{
			Name:     call.Name,
			CallID:   call.ID,
			Response: te.ToResponse(),
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errorResponse(call, ErrCodeExecutionTimeout, err.Error())
	}
	return errorResponse(call, ErrCodeToolCrash, err.Error())
}

// validateHookRewrite re-applies the pre-execution gates to arguments a
// BeforeTool hook rewrote. Without this a hook could redirect a write outside
// the workspace, or past the read-only gate, since the original checks saw only
// the model's arguments.
func (s *Scheduler) applyBeforeToolHook(ctx context.Context, name string, args map[string]any) (map[string]any, ErrorCode, string, bool) {
	if s == nil || s.beforeHook == nil {
		return args, "", "", true
	}
	modArgs, deny, reason, hookErr := s.beforeHook(ctx, name, args)
	if err := ctx.Err(); err != nil {
		return args, ErrCodeToolCrash, err.Error(), false
	}
	if hookErr != nil {
		slog.Warn("before tool hook error", "tool", name, "error", hookErr)
	}
	if deny {
		if reason == "" {
			reason = "tool execution denied by hook"
		}
		return args, ErrCodeHookDenied, reason, false
	}
	if len(modArgs) == 0 {
		return args, "", "", true
	}
	// Merge rather than replace: a hook that returns only the keys it
	// cares about must not silently drop the rest of the call.
	merged := make(map[string]any, len(args)+len(modArgs))
	for k, v := range args {
		merged[k] = v
	}
	for k, v := range modArgs {
		merged[k] = v
	}
	// The gates above ran against the pre-hook arguments, so a rewritten
	// path or content has not been checked yet. Re-run them.
	if code, reason, allowed := s.validateHookRewrite(name, merged); !allowed {
		return merged, code, reason, false
	}
	return merged, "", "", true
}

func (s *Scheduler) runNestedMultimodal(ctx context.Context, name string, args map[string]any) (map[string]any, []provider.InlineData, error) {
	if args == nil {
		args = map[string]any{}
	}
	args = NormalizeToolArgs(name, args)
	if msg, bad := toolArgParseError(args); bad {
		return nil, nil, &ToolError{Code: ErrCodeInvalidArgs, Message: msg}
	}
	canon := canonicalToolName(name)
	if canon == ScriptToolName || IsSubagentTool(canon) {
		return nil, nil, &ToolError{
			Code:    ErrCodeModeRestriction,
			Message: fmt.Sprintf("tool %q is not allowed in scripts", canon),
		}
	}
	if code, reason, ok := s.leaseAllow(name, args); !ok {
		return nil, nil, &ToolError{Code: code, Message: reason}
	}
	if allowed, reason := ProjectBoundaryAllow(s.enforce, name, args, s.workspace); !allowed {
		return nil, nil, &ToolError{Code: ErrCodeProjectBoundary, Message: reason}
	}
	if allowed, reason := s.interactionModeAllow(name, args); !allowed {
		return nil, nil, &ToolError{Code: ErrCodeModeRestriction, Message: reason}
	}
	tool, ok := s.registry.Lookup(name)
	if !ok {
		return nil, nil, &ToolError{Code: ErrCodeUnknownTool, Message: fmt.Sprintf("unknown tool %q", name)}
	}
	if tool.RequiresConfirmation() {
		return nil, nil, &ToolError{Code: ErrCodeUserDenied, Message: "cannot be confirmed inside a batch"}
	}
	if _, interactive := tool.(InteractiveTool); interactive {
		return nil, nil, &ToolError{Code: ErrCodeUserDenied, Message: "interactive tool cannot run inside a batch"}
	}
	next, code, reason, allowed := s.applyBeforeToolHook(ctx, name, args)
	if !allowed {
		return nil, nil, &ToolError{Code: code, Message: reason}
	}
	execCtx := ctx
	if s.lease != nil {
		execCtx = WithContextWriteLease(execCtx, s.lease)
	}
	var mmRes ToolResult
	var err error
	if mm, ok := tool.(MultimodalTool); ok {
		mmRes, err = mm.ExecuteMultimodal(execCtx, next)
	} else {
		var data map[string]any
		data, err = tool.Execute(execCtx, next)
		mmRes = ToolResult{Data: data}
	}
	if err != nil {
		return nil, nil, err
	}
	result := mmRes.Data
	if s.afterHook != nil {
		s.afterHook(ctx, name, next, result)
	}
	return result, mmRes.Images, nil
}

func (s *Scheduler) validateHookRewrite(name string, args map[string]any) (ErrorCode, string, bool) {
	if code, reason, ok := s.leaseAllow(name, args); !ok {
		return code, reason, false
	}
	if allowed, reason := ProjectBoundaryAllow(s.enforce, name, args, s.workspace); !allowed {
		return ErrCodeProjectBoundary, reason, false
	}
	if allowed, reason := s.interactionModeAllow(name, args); !allowed {
		return ErrCodeModeRestriction, reason, false
	}
	if canonicalToolName(name) == WriteFileToolName {
		if err := validateWriteFileArgs(args); err != nil {
			return ErrCodeInvalidArgs, err.Error(), false
		}
	}
	return "", "", true
}

func (s *Scheduler) interactionModeAllow(toolName string, args map[string]any) (bool, string) {
	// Resolved so an MCP tool can present its read-only annotation to the gates.
	// A miss is fine: every gate treats a nil tool as not read-only, and an
	// unknown tool is reported separately by the caller.
	tool, _ := s.registry.Lookup(toolName)
	if s.readOnlyPolicy != nil {
		switch s.readOnlyPolicy() {
		case PolicyStrict:
			if allowed, reason := grillModeAllow(canonicalToolName(toolName), args, tool); !allowed {
				return false, reason
			}
		case PolicyInspect:
			if allowed, reason := inspectModeAllow(canonicalToolName(toolName), args, tool); !allowed {
				return false, reason
			}
		case PolicyShellInspect:
			if allowed, reason := shellInspectAllow(canonicalToolName(toolName), args); !allowed {
				return false, reason
			}
		case PolicyGoalInterview:
			if allowed, reason := goalInterviewAllow(canonicalToolName(toolName), args, tool); !allowed {
				return false, reason
			}
		}
	}
	if s.mode == nil {
		return true, ""
	}
	return InteractionModeAllowTool(s.mode(), tool, toolName, args, s.workspace)
}

// FormatToolSummary returns a short, single-line argument detail for a tool
// invocation (e.g. the target path, shell command, or team member directive),
// used to label live and persisted tool cards. It returns "" when there is no
// concise detail to show.
func FormatToolSummary(toolName string, args map[string]any) string {
	switch canonicalToolName(toolName) {
	case WriteFileToolName:
		if path, err := stringArg(args, ParamFilePath); err == nil {
			return path
		}
	case ShellToolName:
		if cmd, err := stringArg(args, ShellParamCommand); err == nil {
			return truncateOneLine(cmd, 72)
		}
	case TaskToolName, CodeTaskToolName:
		// The description is the card's title in the task group; without it the
		// group falls back to a bare "Task" for every row.
		if desc := optionalStringArg(args, TaskParamDescription); desc != "" {
			return truncateOneLine(desc, 72)
		}
	case WaitUntilToolName:
		if desc := optionalStringArg(args, WaitUntilParamDescription); desc != "" {
			return truncateOneLine(desc, 72)
		}
		if cmd, err := stringArg(args, WaitUntilParamCommand); err == nil {
			return truncateOneLine(cmd, 72)
		}
	case TeamSendToolName, TeamConfigureMemberToolName, TeamCreateMemberToolName,
		TeamWaitToolName, TeamReleaseMemberToolName, TeamStatusToolName:
		return FormatTeamToolSummary(toolName, args)
	}
	return ""
}

// toolResultMaxLines caps how many lines of a tool's textual result are carried
// to the UI card (the full result still goes to the model in the function
// response). The card renderer applies its own visual cap on top of this.
const toolResultMaxLines = 40

// formatToolResult builds the human-readable result text for a completed tool,
// plus the shell exit code (when applicable) and whether the result is an error.
// The write_file diff, when present, is used verbatim so the card shows the
// change. Other tools get a concise summary derived from their result map; an
// "error" key always wins. An empty result falls back to "ok".
// FormatPersistedResult renders a tool response decoded from a session file
// with the same summary text live tool cards show, so reopened history reads
// identically to the original turn. Write diffs are not persisted, so file
// mutations fall back to their result payload.
func FormatPersistedResult(name string, result map[string]any) (text string, exitCode *int, isErr bool) {
	return formatToolResult(name, result, "")
}

func formatToolResult(name string, result map[string]any, writeDiff string) (text string, exitCode *int, isErr bool) {
	if writeDiff != "" {
		return writeDiff, nil, false
	}
	if result == nil {
		return "ok", nil, false
	}
	if errText, ok := result["error"].(string); ok && errText != "" {
		return capLines(errText, toolResultMaxLines), nil, true
	}

	switch canonicalToolName(name) {
	case ShellToolName:
		return formatShellResult(result)
	case ReadFileToolName:
		if path, ok := result["file_path"].(string); ok {
			n := lineCount(asString(result["content"]))
			return fmt.Sprintf("Read %s (%d lines)", path, n), nil, false
		}
	case ListDirectoryToolName:
		if names, ok := result["entries"].([]string); ok {
			return fmt.Sprintf("%d entries", len(names)), nil, false
		}
	case GrepToolName:
		if matches, ok := result["matches"].(string); ok {
			return appendSpillHint(capLines(matches, toolResultMaxLines), result), nil, false
		}
	case FindSymbolToolName:
		return formatFindSymbolResult(result), nil, false
	case SaveMemoryToolName:
		if path, ok := result["path"].(string); ok {
			return fmt.Sprintf("Saved to %s", path), nil, false
		}
	case UpdateScratchpadToolName:
		return formatScratchpadResult(result), nil, false
	case SearchSessionToolName:
		return formatSessionSearchResult(result), nil, false
	case CodeTaskToolName:
		return formatCodeTaskResult(result), nil, false
	case TaskToolName:
		return formatTaskResult(result), nil, false
	case WaitUntilToolName:
		return formatWaitUntilResult(result), waitUntilExitCode(result), false
	case TeamCreateMemberToolName, TeamConfigureMemberToolName, TeamSendToolName,
		TeamWaitToolName, TeamStatusToolName, TeamReleaseMemberToolName:
		if text, errFlag, ok := formatTeamToolResult(name, result); ok {
			return text, nil, errFlag
		}
	}

	// MCP tools (and any other tool) carry their payload under "result".
	if v, ok := result["result"]; ok {
		return capLines(stringifyResult(v), toolResultMaxLines), nil, false
	}
	return "ok", nil, false
}

func formatWaitUntilResult(result map[string]any) string {
	status := asString(result["status"])
	elapsed := asString(result["elapsed"])
	checks, hasChecks := intValue(result["checks"])
	switch status {
	case "ready":
		if hasChecks && elapsed != "" {
			return fmt.Sprintf("Ready after %s (%d checks)", elapsed, checks)
		}
		return "Ready"
	case "timeout":
		if elapsed != "" {
			return fmt.Sprintf("Timed out after %s", elapsed)
		}
		return "Timed out"
	case "canceled":
		return "Canceled"
	}
	if text := strings.TrimSpace(asString(result["output"])); text != "" {
		return capLines(text, toolResultMaxLines)
	}
	return "ok"
}

func waitUntilExitCode(result map[string]any) *int {
	switch v := result["exit_code"].(type) {
	case int:
		return &v
	case int64:
		n := int(v)
		return &n
	case float64:
		n := int(v)
		return &n
	}
	return nil
}

// formatCodeTaskResult renders a coding subagent's card: what it wrote, any
// staleness warning, then its report. The file list leads because a lease that
// touched the wrong thing is the failure the user most needs to catch. A
// non-completed hand-off status and a failed checks run are surfaced first so
// they cannot hide below a long report.
func formatCodeTaskResult(result map[string]any) string {
	var parts []string
	if status := asString(result["status"]); status != "" && status != "completed" {
		head := "Subagent " + status
		if n, ok := intValue(result["tool_calls"]); ok && n > 0 {
			head += fmt.Sprintf(" after %d tool call(s)", n)
		}
		if attempt, ok := intValue(result["attempt"]); ok && attempt > 0 {
			if max, mok := intValue(result["max_attempts"]); mok && max > 0 {
				head += fmt.Sprintf(" (attempt %d of %d)", attempt, max)
			}
		}
		parts = append(parts, head)
	}
	if via := asString(result["via"]); via != "" {
		parts = append(parts, "via "+via)
	}
	if written := stringSlice(result["files_written"]); len(written) == 0 {
		written = stringSlice(result["files_changed"])
		if len(written) > 0 {
			parts = append(parts, fmt.Sprintf("Wrote %d file(s): %s", len(written), strings.Join(written, ", ")))
		} else {
			parts = append(parts, "No files written")
		}
	} else {
		parts = append(parts, fmt.Sprintf("Wrote %d file(s): %s", len(written), strings.Join(written, ", ")))
	}
	if checks, ok := result["checks"].(map[string]any); ok {
		if ran, _ := checks["ran"].(bool); ran {
			if okFlag, _ := checks["ok"].(bool); okFlag {
				parts = append(parts, "Checks passed")
			} else {
				parts = append(parts, "Checks FAILED")
			}
		}
	}
	if review, ok := result["review"].(map[string]any); ok {
		if verdict, _ := review["verdict"].(string); verdict != "" {
			parts = append(parts, fmt.Sprintf("Review: %s", strings.ToUpper(verdict)))
		}
		if findings := strings.TrimSpace(asString(review["findings"])); findings != "" {
			parts = append(parts, findings)
		}
	}
	if warn := asString(result["stale_warnings"]); warn != "" {
		parts = append(parts, warn)
	}
	if text := strings.TrimSpace(asString(result["result"])); text != "" {
		parts = append(parts, text)
	}
	if next := strings.TrimSpace(asString(result["next_step"])); next != "" {
		parts = append(parts, next)
	}
	return capLines(strings.Join(parts, "\n"), toolResultMaxLines)
}

// formatTaskResult renders a research subagent's card: a non-completed status
// head, the routing badge (when the child ran a different provider/model than
// the parent), then its report.
func formatTaskResult(result map[string]any) string {
	var parts []string
	if status := asString(result["status"]); status != "" && status != "completed" {
		head := "Subagent " + status
		if n, ok := intValue(result["tool_calls"]); ok && n > 0 {
			head += fmt.Sprintf(" after %d tool call(s)", n)
		}
		parts = append(parts, head)
	}
	if via := asString(result["via"]); via != "" {
		parts = append(parts, "via "+via)
	}
	if text := strings.TrimSpace(asString(result["result"])); text != "" {
		parts = append(parts, text)
	}
	return capLines(strings.Join(parts, "\n"), toolResultMaxLines)
}

// stringSlice reads a []string or a []any of strings, since a value can reach
// here either directly from a built-in tool or round-tripped through JSON.
func stringSlice(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := e.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// formatFindSymbolResult renders a find_symbol result: a one-line count header
// (definitions/references) followed by the capped match list.
func formatFindSymbolResult(result map[string]any) string {
	count, _ := intValue(result["count"])
	if count == 0 {
		return "no symbols found"
	}
	defs, _ := intValue(result["definitions"])
	refs, _ := intValue(result["references"])
	header := fmt.Sprintf("%d symbols (%d defs, %d refs)", count, defs, refs)
	if truncated, ok := result["truncated"].(bool); ok && truncated {
		header += " [truncated]"
	}
	matches := asString(result["matches"])
	if matches == "" {
		return header
	}
	return appendSpillHint(header+"\n"+capLines(matches, toolResultMaxLines), result)
}

// formatScratchpadResult renders an update_scratchpad result. The note itself is
// echoed so the user can see what the model chose to remember without running
// /scratchpad show.
func formatScratchpadResult(result map[string]any) string {
	note := strings.TrimSpace(asString(result["content"]))
	if note == "" {
		return "Scratchpad cleared"
	}
	runes, _ := intValue(result["runes"])
	header := fmt.Sprintf("Scratchpad updated (%d runes)", runes)
	if truncated, ok := result["truncated"].(bool); ok && truncated {
		header += " [truncated to fit]"
	}
	return capLines(header+"\n"+note, toolResultMaxLines)
}

// formatSessionSearchResult renders a search_session result.
func formatSessionSearchResult(result map[string]any) string {
	count, _ := intValue(result["count"])
	if count == 0 {
		return "no matches in this session"
	}
	header := fmt.Sprintf("%d match(es)", count)
	if truncated, ok := result["truncated"].(bool); ok && truncated {
		header += " [more exist; showing the most recent]"
	}
	matches := asString(result["matches"])
	if matches == "" {
		return header
	}
	return capLines(header+"\n"+matches, toolResultMaxLines)
}

// formatShellResult renders a run_shell_command result: the tail of the captured
// output plus a non-zero exit code as an error.
// FormatShellResult renders a run_shell_command result for a tool card.
func FormatShellResult(result map[string]any) (string, *int, bool) {
	return formatShellResult(result)
}

func formatShellResult(result map[string]any) (string, *int, bool) {
	output := strings.TrimSpace(asString(result["output"]))
	if output == "" {
		output = "(no output)"
	}
	output = appendSpillHint(capLines(output, toolResultMaxLines), result)
	if code, ok := intValue(result["exit_code"]); ok {
		c := code
		return output, &c, c != 0
	}
	return output, nil, false
}

// stringifyResult renders an MCP/structured result value as text: strings pass
// through; everything else is JSON-encoded for a compact preview.
func stringifyResult(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if b, err := json.MarshalIndent(v, "", "  "); err == nil {
		return string(b)
	}
	return fmt.Sprintf("%v", v)
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

// intValue extracts an int from the common numeric types that survive a
// map[string]any round-trip.
func intValue(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func lineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// capLines trims s to the last max lines, prefixing a "… N more lines" note when
// truncated, so a card shows the most recent (most relevant) output.
func capLines(s string, max int) string {
	s = strings.TrimRight(s, "\n")
	if max <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	if len(lines) <= max {
		return s
	}
	hidden := len(lines) - max
	tail := lines[len(lines)-max:]
	return fmt.Sprintf("… %d more lines\n%s", hidden, strings.Join(tail, "\n"))
}

// truncateOneLine collapses s to its first line and caps it at max runes,
// appending an ellipsis when truncated.
func truncateOneLine(s string, max int) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func formatConfirmSummary(toolName string, args map[string]any) string {
	switch toolName {
	case WriteFileToolName:
		if path, ok := args[ParamFilePath]; ok {
			return fmt.Sprintf("write %v", path)
		}
	case ShellToolName:
		if cmd, ok := args[ShellParamCommand]; ok {
			return fmt.Sprintf("run %v", cmd)
		}
	case WebFetchToolName:
		if prompt, ok := args[ParamPrompt].(string); ok {
			valid, _ := web.ParsePrompt(prompt)
			if len(valid) > 0 {
				return fmt.Sprintf("fetch %s", valid[0])
			}
		} else if u, ok := args[ParamURL].(string); ok {
			return fmt.Sprintf("fetch %s", u)
		}
	case SaveMemoryToolName:
		if text, ok := args[SaveMemoryParamText].(string); ok {
			return fmt.Sprintf("remember: %s", text)
		}
	case WaitUntilToolName:
		if cmd, ok := args[WaitUntilParamCommand]; ok {
			return fmt.Sprintf("wait until %v", cmd)
		}
	case CodeTaskToolName:
		// The lease is the whole decision the user is being asked to make, so it
		// goes in the summary rather than the description of the task.
		lease, err := ParseWriteLease(args[CodeTaskParamWritePaths])
		if err != nil {
			return fmt.Sprintf("%s (invalid write_paths)", toolName)
		}
		desc, _ := args[TaskParamDescription].(string)
		if desc == "" {
			desc = "coding subagent"
		}
		return fmt.Sprintf("%s — may write %s", desc, lease.String())
	}
	return toolName
}
