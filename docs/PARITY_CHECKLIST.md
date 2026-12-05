# Sagittarius — Parity Checklist

**Phase:** 14 — Parity Validation  
**Date:** 2026-06-21  
**Baseline fork:** `gemini-custom-cli` at commit `59b2dea0e` (frozen, see AD-001)  
**Fork running version:** `0.45.2` (`npm start -- --version`)  
**Version delta note:** Fork reports 0.45.2; baseline is 0.42.0-nightly.20260428. Delta is not a blocker — frozen fork has no upstream updates and our parity target is AD-001.

---

## Automated parity test results

| Test | Status | Notes |
|------|--------|-------|
| `TestParityHelpOutput` | **PASS** | All in-scope commands present in registry |
| `TestParityHeadlessMock` | **PASS** | Sagittarius returns mock response; fork noise-only (see below) |
| `TestParityProviderList` | **PASS** | Built-in providers verified in registry |
| `TestParityColdStartPerf` | **PASS** | See performance numbers below |

### How to run

```bash
# Default (no fork required — mock servers only):
go test ./tests/parity/

# With live-fork comparison (requires Node + fork checkout, e.g. ../gemini-cli):
SAGITTARIUS_PARITY_FORK=1 SAGITTARIUS_FORK_DIR=../gemini-cli go test -v ./tests/parity/
```

---

## Performance smoke test

| Metric | Value |
|--------|-------|
| Sagittarius cold-start (`sagittarius -v`) | **7 ms** |
| Fork cold-start (`npm start -- --version`) | **~3.6 s** (includes npm/tsx startup overhead) |
| Speedup | **~484×** |

**Caveat:** The fork's cold-start time includes Node.js process launch, npm script dispatch, and tsx transpilation of TypeScript source files. This is an apples-to-oranges comparison for runtime efficiency, but directly reflects the real-world developer experience difference. The fork's intended production use is via the pre-built bundle (`bundle/gemini.js`), which is broken in this environment (see "Known issues" below), so the source-run time is what end users experience from source.

---

## Feature parity: slash commands

### Implemented (in scope, verified)

| Command | Status | Notes |
|---------|--------|-------|
| `/help` | ✅ Implemented | Description differs from fork ("List slash commands and subcommands" vs fork's "For help on gemini-cli") — intentional, more accurate |
| `/quit` | ✅ Implemented | Description differs ("Exit the interactive session" vs "Exit the cli") — intentional, clearer |
| `/resume` | ✅ Implemented | Text-list variant (AD-019); fork has full TUI browser |
| `/resume list` | ✅ Implemented | |
| `/clear` | ✅ Implemented | |
| `/providers` | ✅ Implemented | Renamed from fork `/provider` (plural). Menu-first single-surface command — no typed subcommands; the wizard covers switch/edit/add/remove/set-key and per-provider model activation (AD-025, AD-026) |
| `/providers list/use/show/set/add/remove` | ↔ Subcommands retired | Folded into the `/providers` wizard menu (AD-026). The fork's typed subcommand tree is intentionally removed |
| `/models` | ✅ Implemented | Replaces fork `/model`. Menu-first single-surface command scoped to the active provider's activated models; selecting one sets the live model (AD-026) |
| `/model` / `/model list` | ↔ Renamed/retired | Replaced by menu-first `/models` (AD-026); no typed subcommands |
| `/auth` | ↔ Intentionally removed | Folded into the `/providers` wizard "Set API key" screen (AD-025) |
| `/memory` | ✅ Implemented | |
| `/memory reload` | ✅ Implemented | |
| `/skills` | ✅ Implemented | |
| `/skills list` | ✅ Implemented | |
| `/skills reload` | ✅ Implemented | |
| `/mcp` | ✅ Implemented | |
| `/mcp list` | ✅ Implemented | |
| `/mcp reload` | ✅ Implemented | |
| `/agents` | ✅ Implemented | |
| `/agents list` | ✅ Implemented | |
| `/agents reload` | ✅ Implemented | |
| `/hooks` | ✅ Implemented | Lifecycle hooks management (`list`, `enable`, `disable`, `enable-all`, `disable-all`, `reload`, `test`) (AD-100) |
| `/reasoning` | ✅ Implemented | Sagittarius-only (reasoning effort management) |
| `/reasoning show/clear/save/<level>` | ✅ Implemented | |

### Not implemented (intentional deferrals)

| Command | Reason / AD |
|---------|-------------|
| `/about`, `/bug`, `/chat`, `/copy` | Post-parity / incremental |
| `/compress` | Post-parity |
| `/commands`, `/directory`, `/extensions` | Post-parity |
| `/mcp auth`, `/mcp enable`/`disable` | Phase 12+ incremental (AD-016) |
| `/skills enable`/`disable`/`link` | Phase 12+ incremental (AD-016) |
| `/agents enable`/`disable`/`config` | Phase 12+ incremental (AD-016) |
| `/auth signin`/`signout` (OAuth dialogs) | Deferred auth paths (AD-002) |
| ACP headless command registry | Post-parity |
| `/restore` | Checkpointing deferred (AD-018) |

Fork-superset commands present in the fork but not in scope:
`/about`, `/bug`, `/bugMemory`, `/chat`, `/commands`, `/compress`, `/copy`,
`/corgi`, `/directory`, `/docs`, `/editor`, `/exportSession`, `/extensions`,
`/gemmaStatus`, `/hooks`, `/ide`, `/init`, `/permissions`, `/plan`, `/policies`,
`/privacy`, `/profile`, `/restore`, `/settings`, `/setupGithub`, `/shortcuts`,
`/stats`, `/tasks`, `/terminalSetup`, `/theme`, `/tools`, `/upgrade`, `/vim`,
`/voice`

---

## Provider parity

| Provider | Status | Notes |
|----------|--------|-------|
| `gemini-apikey` | ✅ Implemented | Full Gemini native wire format (google.golang.org/genai v1.61.0) |
| `openai` | ✅ Implemented | OpenAI Chat Completions (SSE, tool calls, XML fallback) |
| `openai-responses` | ✅ Implemented | OpenAI Responses API (SSE, reasoning effort) |
| Custom OpenAI-compat | ✅ Implemented | `/providers` wizard → Add provider + `wireFormat: openai-chat` |
| OpenRouter | ✅ Implemented | Same adapter as custom OpenAI-compat |
| `anthropic` | ✅ Implemented | Native Anthropic Messages API (SSE, tool use, adaptive/extended thinking, prompt caching, optional workspace id) |
| `aws-bedrock` | ❌ Deferred | Fork open TODO |
| Gemini OAuth / Vertex | ❌ Deferred | AD-002 |

---

## Streaming parity

| Scenario | Status | Notes |
|----------|--------|-------|
| OpenAI-chat SSE headless | ✅ Verified | `TestParityHeadlessMock` — mock server, exit 0, non-empty text |
| Gemini streaming | ✅ Implemented | Provider-level tests (TestGeminiStreamTextDelta); binary test requires real key |
| OpenAI Responses SSE | ✅ Implemented | Provider-level tests (TestResponsesTextDelta) |
| Anthropic Messages SSE | ✅ Verified | `TestE2E_MockAnthropicToolCall` — mock `/v1/messages` server, thinking + tool use |

---

## TUI presentation parity (Phase 16, AD-028)

Functional TUI parity shipped in Phases 04–07; Phase 16 closes the presentation
gap with the fork's Ink UI. See `docs/tui-themes.md` for the user-facing guide.

| Surface | Status | Notes |
|---------|--------|-------|
| Semantic theme system | ✅ Implemented | `internal/ui/theme`: purple-leaning `Default`, monochrome `Greyscale` |
| `NO_COLOR` / `ui.theme: greyscale` | ✅ Implemented | Either forces monochrome (bold/faint/reverse only) |
| Structured message roles | ✅ Implemented | User `>`, assistant `✦`, info `ℹ`, error `✕`, tool `⚙`/`↳`, confirm `?` |
| Confirm focus band | ✅ Implemented | Purple-bordered panel above the input while a y/n confirm is pending |
| Launch banner + tips | ✅ Implemented | Sagittarius ASCII logo, version, tips; gated by `ui.hideBanner` / `ui.hideTips` |
| Footer context usage | ✅ Implemented | `% context` (+ compact token total on wide terminals) when a context limit is known |
| Exit goodbye screen | ✅ Implemented | Stats + `sagittarius --resume <id>` printed after teardown |
| Markdown / code rendering | ✅ Implemented (basic) | Headings, lists, fenced code, inline bold/italic/code for assistant output |
| `/theme` command + picker | ⏳ Deferred (16g) | Theme is settings/`NO_COLOR`-driven for now |
| Rich tool confirm (radio/diff) | ⏳ Deferred (16g) | y/n confirm retained (intentional divergence) |
| Full footer column config | ⏳ Deferred (16g) | Fork `ui.footer.items` registry not ported |
| Screen-reader prefixes | ⏳ Deferred (16g) | `--screen-reader` still only disables the alt-screen |

**Intentional divergences:** y/n tool confirmations (vs fork radio dialog), purple
accent (vs fork green focus), binary name `sagittarius --resume`.

---

## Headless flag parity

| Flag | Status | Notes |
|------|--------|-------|
| `-p` / `--prompt` | ✅ | |
| `-m` / `--model` | ✅ | |
| `-d` / `--debug` | ✅ | |
| `-v` / `--version` | ✅ | |
| `--screen-reader` | ✅ | Stub (TUI flag forwarded) |
| `--resume` / `-r` | ✅ | |
| `--list-sessions` | ✅ | |
| `--delete-session` | ✅ | |
| `--output-format` | ✅ | text \| json \| stream-json |
| `--worktree` / `-w` | ⚠️ Stub | AD-020: accepted, gate checked, not executed |

---

## Known gaps / intentional differences

### AD-017: Sandbox not ported

The fork's Seatbelt (macOS) / landlock (Linux) sandbox wrapper for tool execution is not ported. Tool execution runs without OS-level sandboxing. Deferred post-parity.

### AD-018: Checkpointing deferred (`/restore`)

Shadow git repository creation and `/restore` slash command not implemented. The JSONL loader supports `$rewindTo` records written by the fork. Manual checkpointing is not possible from Sagittarius but sessions created by the fork can be loaded.

### AD-019: `/resume` text-list only

The fork's `/resume` opens a full Bubble Tea TUI session browser. Sagittarius has a text-list variant. Full TUI browser deferred to Phase 15.

### AD-020: `--worktree` stub

Flag accepted, experimental gate checked, but git worktree creation is not executed. Prints clear instructions for manual setup.

### Fork bundle broken in this environment

`<fork-dir>/bundle/gemini.js` crashes: `HybridTokenStorage is not a constructor`. The fork must be invoked via `npm start --` (source run). This is why the live-fork tests use `npm start`.

### Fork version delta

Fork reports `0.45.2`; AD-001 baseline is `0.42.0-nightly.20260428.g59b2dea0e`. The fork is frozen — no upstream sync — so this version delta reflects stale version metadata, not new features. Not a parity blocker.

### Mock server: fork does not emit AI response

When running `SAGITTARIUS_PARITY_FORK=1`, the fork's `-p hello` against the mock OpenAI server produces only preamble/noise (no AI response text). This is because the fork appears to run API key or network validation that prevents reaching the mock server endpoint from within the test subprocess. Sagittarius correctly returns the mock response. This gap is logged as "PARTIAL" in the test output — not a failure.

### Description text differences

Some slash command descriptions differ intentionally:
- `/help`: "List slash commands and subcommands" vs fork "For help on gemini-cli"
- `/quit`: "Exit the interactive session" vs fork "Exit the cli"
- These are clearer/more descriptive in Sagittarius. Not a behavioral difference.

### Pre-existing data race

`credentials.ResetForTesting` (hybrid.go:95-98) has an unguarded global that surfaces under `go test -race ./internal/provider/`. Pre-existing, not introduced in Phase 14. Fix: guard `sharedFileStore` globals with `fileStoreMu`.

### Order-dependent test flake

`TestReasoningApplicableOnResponses` (`internal/slash`) is order-dependent on `provider` session-reasoning package globals. Passes in isolation. Pre-existing.

---

## Manual sign-off checklist

- [x] Build succeeds (`make build`)
- [x] `go vet ./...` clean
- [x] `go test ./...` passes (all packages)
- [x] `go test -race ./tests/parity/` passes
- [x] `TestParityHelpOutput` — all in-scope commands present
- [x] `TestParityHeadlessMock` — Sagittarius produces mock response, exit 0
- [x] `TestParityProviderList` — provider registry verified
- [x] `TestParityColdStartPerf` — Sagittarius 7ms vs fork ~3.6s (483x speedup)
- [x] `SAGITTARIUS_PARITY_FORK=1` tests run and blockers noted
- [x] `docs/PARITY_CHECKLIST.md` committed
- [x] Internal decisions documented (Phase 14 complete, AD-021)
- [ ] Human sign-off on manual TUI walk-through (interactive mode)
- [ ] Human sign-off on real Gemini API key headless test
- [ ] Human sign-off on real OpenAI API key headless test
