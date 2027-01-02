// Phase 4a: MCP & Tools Settings tab (MCP Servers, Tools Inventory, Skills & Agents).
// Uses vanilla TypeScript, Bootstrap 5, and .sag-prov-* / .sag-dialog-prov CSS
// classes with safe DOM construction and no inline style attributes.

import { confirmAction } from "./confirm.ts";
import { btn, clearNode, el, formatError, isIMEComposing } from "./dom.ts";
import { rpc } from "./rpc.ts";
import type {
  AgentInfoItem,
  CatalogGetResult,
  MCPListResult,
  MCPOAuthStartResult,
  MCPServerForm,
  MCPServerItem,
  MCPToolGroup,
  MCPToolItem,
  SkillInfoItem,
  ToolsListResult,
} from "./types.ts";

export type MCPToolsSubTab = "mcp" | "tools" | "skills";
export type MCPServerHealthTone = "ok" | "warn" | "error" | "disabled" | "idle";
export type ToolsFilterChip = "all" | "enabled" | "disabled" | "readonly";

export interface KVPair {
  key: string;
  value: string;
}

export interface MCPServerHealth {
  label: string;
  tone: MCPServerHealthTone;
}

export interface MCPToolsCallbacks {
  onNotify?: (msg: string, isError?: boolean) => void;
}

const SECRET_PREFIX = "${secret:";
const SECRET_SUFFIX = "}";

/**
 * Returns true when a value is a keychain placeholder reference (`${secret:...}`).
 * Used by the structured K/V editor to display masked secret badges and avoid
 * overwriting stored keychain references during unrelated edits.
 */
export function isSecretPlaceholder(val: string): boolean {
  const trimmed = val.trim();
  return (
    trimmed.startsWith(SECRET_PREFIX) &&
    trimmed.endsWith(SECRET_SUFFIX) &&
    trimmed.length > SECRET_PREFIX.length + SECRET_SUFFIX.length
  );
}

/**
 * Parses the comma-separated `K=V` wire format used by MCPServerForm env and
 * headers fields, skipping empty segments and preserving `=` inside values.
 */
export function parseKVString(raw: string): KVPair[] {
  const trimmed = raw.trim();
  if (!trimmed) return [];
  const pairs: KVPair[] = [];
  for (const segment of trimmed.split(",")) {
    const item = segment.trim();
    if (!item) continue;
    const eqIdx = item.indexOf("=");
    if (eqIdx <= 0) continue;
    const key = item.slice(0, eqIdx).trim();
    if (!key) continue;
    const value = item.slice(eqIdx + 1).trim();
    pairs.push({ key, value });
  }
  return pairs;
}

/**
 * Validates structured K/V rows against the comma-separated `K=V` wire format
 * accepted by the daemon. Returns a clear user-facing error for the first
 * invalid non-empty row, or null when all rows can be serialized losslessly.
 */
export function validateKVPairs(
  pairs: ReadonlyArray<KVPair>,
  fieldLabel: string,
): string | null {
  for (let i = 0; i < pairs.length; i += 1) {
    const pair = pairs[i];
    if (!pair) continue;
    const key = pair.key.trim();
    const value = pair.value.trim();
    if (!key && !value) continue;
    const rowNum = i + 1;
    if (!key) {
      return `${fieldLabel} row ${rowNum} has a value without a key.`;
    }
    if (key.includes("=") || key.includes(",")) {
      return `${fieldLabel} key "${key}" cannot contain "=" or ",".`;
    }
    if (value.includes(",")) {
      return `${fieldLabel} value for "${key}" cannot contain commas (",") because entries are comma-separated.`;
    }
  }
  return null;
}

/**
 * Serializes structured key/value rows back into the comma-separated `K=V`
 * format expected by the daemon, skipping rows with blank keys.
 */
export function serializeKVPairs(pairs: readonly KVPair[]): string {
  const parts: string[] = [];
  for (const pair of pairs) {
    const key = pair.key.trim();
    if (!key) continue;
    const value = pair.value.trim();
    parts.push(`${key}=${value}`);
  }
  return parts.join(",");
}

/** Daemon MCP status reported when a server is waiting on OAuth sign-in. */
const MCP_STATUS_AUTH_REQUIRED = "auth_required";

/**
 * Badge label for servers waiting on OAuth sign-in, shared by the MCP Servers
 * rows and the Tools Inventory headers so both tabs describe the state the same way.
 */
const MCP_NEEDS_SIGN_IN_LABEL = "Needs Sign-In";

/**
 * Tooltip on the edit modal's OAuth button once the form has unsaved edits:
 * sign-in uses the saved config, so signing in against stale settings would
 * authenticate the wrong URL or client.
 */
const OAUTH_SIGN_IN_DIRTY_TITLE = "Save changes before signing in";

/**
 * Reports whether a raw daemon MCP status means the server needs OAuth sign-in.
 * Centralized so the servers tab, the save auto-chain, and the Tools Inventory
 * agree on the same case- and whitespace-insensitive comparison.
 */
export function isMCPAuthRequired(status: string | undefined): boolean {
  return (status ?? "").trim().toLowerCase() === MCP_STATUS_AUTH_REQUIRED;
}

/**
 * Classifies an MCP server's health into a color-blind-safe label and tone so
 * rows clearly distinguish connected, errored, disabled, and idle servers.
 */
export function classifyMCPServerHealth(srv: MCPServerItem): MCPServerHealth {
  const status = (srv.status ?? "").trim().toLowerCase();
  if (srv.disabled || status === "disabled") {
    return { label: "Disabled", tone: "disabled" };
  }
  if (isMCPAuthRequired(status)) {
    return { label: MCP_NEEDS_SIGN_IN_LABEL, tone: "warn" };
  }
  if ((srv.lastError ?? "").trim() !== "" || status === "error" || status === "failed") {
    return { label: "Error", tone: "error" };
  }
  if (status === "connected" || status === "ready") {
    return { label: "Connected", tone: "ok" };
  }
  if (status === "connecting") {
    return { label: "Connecting", tone: "idle" };
  }
  return { label: "Idle", tone: "idle" };
}

/**
 * Filters MCP tool items by the active filter chip and a case-insensitive
 * search query matching tool name, wire name, or description.
 */
export function filterToolsByChip(
  tools: readonly MCPToolItem[],
  chip: ToolsFilterChip,
  query: string,
): MCPToolItem[] {
  const q = query.trim().toLowerCase();
  return tools.filter((tool) => {
    if (chip === "enabled" && !tool.enabled) return false;
    if (chip === "disabled" && tool.enabled) return false;
    if (chip === "readonly" && !tool.readOnly && !tool.readOnlyFromHint && !tool.readOnlyFromPattern) return false;
    if (!q) return true;
    return (
      tool.name.toLowerCase().includes(q) ||
      tool.wireName.toLowerCase().includes(q) ||
      (tool.description ?? "").toLowerCase().includes(q)
    );
  });
}

/**
 * Filters skills or subagent definitions by a case-insensitive search query
 * across name, description, and optional source metadata.
 */
export function filterSkillsAndAgents<
  T extends { name: string; description?: string; source?: string },
>(items: readonly T[], query: string): T[] {
  const q = query.trim().toLowerCase();
  if (!q) return [...items];
  return items.filter(
    (item) =>
      item.name.toLowerCase().includes(q) ||
      (item.description ?? "").toLowerCase().includes(q) ||
      (item.source ?? "").toLowerCase().includes(q),
  );
}

function assertNever(value: never): never {
  throw new Error(`Unhandled variant: ${String(value)}`);
}

function healthDotClass(tone: MCPServerHealthTone): string {
  switch (tone) {
    case "ok":
      return "sag-prov-dot";
    case "warn":
      return "sag-prov-dot sag-prov-dot-warn";
    case "error":
      return "sag-prov-dot bg-danger";
    case "disabled":
      return "sag-prov-dot bg-secondary";
    case "idle":
      return "sag-prov-dot sag-prov-dot-warn";
    default:
      return assertNever(tone);
  }
}

function healthBadgeClass(tone: MCPServerHealthTone): string {
  switch (tone) {
    case "ok":
      return "badge text-bg-success";
    case "warn":
      return "badge text-bg-warning text-dark";
    case "error":
      return "badge text-bg-danger";
    case "disabled":
      return "badge text-bg-secondary";
    case "idle":
      return "badge text-bg-dark border border-secondary";
    default:
      return assertNever(tone);
  }
}

function formatScopeLabel(scope: string): string {
  const lower = scope.trim().toLowerCase();
  if (lower === "project") return "Project";
  if (lower === "global") return "Global";
  return scope;
}

function createFlashSlot(): {
  node: HTMLElement;
  show: (msg: string, isErr?: boolean) => void;
  clear: () => void;
} {
  const node = el("div", { className: "d-none mb-3", attrs: { role: "status" } });
  return {
    node,
    show(msg: string, isErr = false): void {
      if (!msg) {
        node.className = "d-none mb-3";
        node.textContent = "";
        return;
      }
      node.className = isErr
        ? "alert alert-danger py-2 px-3 small mb-3"
        : "alert alert-info py-2 px-3 small mb-3";
      node.setAttribute("role", isErr ? "alert" : "status");
      node.textContent = msg;
    },
    clear(): void {
      node.className = "d-none mb-3";
      node.textContent = "";
    },
  };
}

interface KVEditorHandle {
  el: HTMLElement;
  pairs: () => KVPair[];
  serialize: () => string;
}

interface KVEditorRow {
  keyInput: HTMLInputElement;
  valueInput: HTMLInputElement;
  secretPlaceholder: string | null;
}

/**
 * Builds a structured Key/Value row editor for MCP env vars and HTTP headers.
 * Preserves `${secret:...}` keychain placeholders unless the user explicitly
 * clicks Replace, preventing accidental secret loss on unrelated edits.
 */
function createKVEditor(opts: {
  idPrefix: string;
  label: string;
  keyPlaceholder: string;
  valuePlaceholder: string;
  initialRaw: string;
  onDirty: () => void;
}): KVEditorHandle {
  const wrap = el("div", { className: "sag-prov-field-full" });
  const rowsWrap = el("div", { className: "d-flex flex-column gap-2" });
  const rows: KVEditorRow[] = [];

  const appendRow = (initialKey = "", initialValue = ""): void => {
    const isSecret = isSecretPlaceholder(initialValue);
    const keyInput = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        placeholder: opts.keyPlaceholder,
        "aria-label": `${opts.label} key`,
      },
    });
    keyInput.value = initialKey;

    const valueInput = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: isSecret ? "password" : "text",
        placeholder: opts.valuePlaceholder,
        "aria-label": `${opts.label} value`,
      },
    });
    valueInput.value = isSecret ? "" : initialValue;

    const rowState: KVEditorRow = {
      keyInput,
      valueInput,
      secretPlaceholder: isSecret ? initialValue.trim() : null,
    };
    rows.push(rowState);

    keyInput.addEventListener("input", opts.onDirty);
    valueInput.addEventListener("input", () => {
      if (rowState.secretPlaceholder !== null) {
        rowState.secretPlaceholder = null;
      }
      opts.onDirty();
    });

    const valueCell = el("div", { className: "d-flex align-items-center gap-2 flex-grow-1 min-w-0" });
    if (isSecret) {
      const secretBadge = el("span", {
        className: "badge text-bg-info flex-shrink-0",
        text: "Keychain",
        title: `Stored in OS keychain as ${initialValue.trim()}`,
      });
      const maskedLabel = el("span", {
        className: "small text-secondary font-monospace text-truncate flex-grow-1",
        text: initialValue.trim(),
        title: initialValue.trim(),
      });
      const replaceBtn = btn("Replace", "btn btn-sm btn-outline-secondary py-0 flex-shrink-0", () => {
        rowState.secretPlaceholder = null;
        clearNode(valueCell);
        valueInput.type = "password";
        valueInput.placeholder = "Enter new secret value";
        valueCell.appendChild(valueInput);
        valueInput.focus();
        opts.onDirty();
      });
      valueCell.append(secretBadge, maskedLabel, replaceBtn);
    } else {
      valueCell.appendChild(valueInput);
    }

    const rowEl = el("div", { className: "d-flex align-items-center gap-2" }, [
      el("div", { className: "w-25 flex-shrink-0" }, [keyInput]),
      valueCell,
    ]);

    const removeBtn = btn(
      "Remove",
      "btn btn-sm btn-outline-danger py-0 flex-shrink-0",
      () => {
        const idx = rows.indexOf(rowState);
        if (idx >= 0) {
          rows.splice(idx, 1);
        }
        rowEl.remove();
        opts.onDirty();
      },
      { "aria-label": `Remove ${opts.label} row` },
    );
    rowEl.appendChild(removeBtn);
    rowsWrap.appendChild(rowEl);
  };

  const initialPairs = parseKVString(opts.initialRaw);
  for (const pair of initialPairs) {
    appendRow(pair.key, pair.value);
  }

  const addBtn = btn("+ Add row", "btn btn-sm btn-outline-secondary mt-2", () => {
    appendRow("", "");
    const last = rows[rows.length - 1];
    last?.keyInput.focus();
    opts.onDirty();
  });

  wrap.append(
    el("div", { className: "d-flex justify-content-between align-items-center mb-1" }, [
      el("label", {
        className: "form-label small mb-0 fw-semibold",
        text: opts.label,
        attrs: { for: `${opts.idPrefix}-add` },
      }),
    ]),
    rowsWrap,
    addBtn,
  );
  addBtn.id = `${opts.idPrefix}-add`;

  const readPairs = (): KVPair[] =>
    rows.map((r) => ({
      key: r.keyInput.value,
      value: r.secretPlaceholder !== null ? r.secretPlaceholder : r.valueInput.value,
    }));

  return {
    el: wrap,
    pairs: readPairs,
    serialize(): string {
      return serializeKVPairs(readPairs());
    },
  };
}

interface OpenMCPOAuthModalOptions {
  sessionId: string;
  serverName: string;
  onSignedIn: (message: string) => Promise<void>;
  onNotify?: (msg: string, isError?: boolean) => void;
}

/**
 * Opens a stacked <dialog> modal to run an interactive MCP OAuth 2.1
 * Authorization Code + PKCE flow. Opens the system browser automatically, waits
 * for loopback callback completion, and exposes link copy + manual callback URL
 * paste for remote SSH workspaces.
 */
function openMCPOAuthModal(opts: OpenMCPOAuthModalOptions): void {
  const { sessionId, serverName, onSignedIn, onNotify } = opts;

  let activeFlowId = "";
  let settled = false;
  let cancelled = false;
  let completingManual = false;

  const dlg = el("dialog", {
    className: "sag-dialog-prov shadow-lg",
    attrs: { "aria-label": `Sign in to ${serverName}` },
  });
  document.body.appendChild(dlg);
  dlg.addEventListener("close", () => {
    dlg.remove();
  });

  const cancelAndClose = (): void => {
    if (settled) {
      dlg.close();
      return;
    }
    cancelled = true;
    settled = true;
    if (activeFlowId) {
      void rpc.mcpOAuthCancel(sessionId, activeFlowId).catch(() => {});
    }
    dlg.close();
  };

  dlg.addEventListener("cancel", (ev) => {
    ev.preventDefault();
    cancelAndClose();
  });

  const headCancelBtn = btn(
    "Cancel (Esc)",
    "btn btn-sm btn-outline-secondary py-0",
    cancelAndClose,
    { "aria-label": "Cancel OAuth sign-in" },
  );
  const headEl = el("div", { className: "sag-prov-modal-head" }, [
    el("div", { className: "sag-prov-modal-title-wrap" }, [
      el("h3", { className: "h6 mb-0 fw-semibold", text: `Sign In to MCP Server: ${serverName}` }),
    ]),
    headCancelBtn,
  ]);

  const bodyEl = el("div", { className: "sag-prov-modal-body" });
  const errorBox = el("div", {
    className: "alert alert-danger py-2 px-3 small mb-3 d-none",
    attrs: { role: "alert" },
  });
  const infoBox = el("div", {
    className: "alert alert-info py-2 px-3 small mb-3 d-none",
    attrs: { role: "status" },
  });
  const setError = (msg: string): void => {
    if (!msg) {
      errorBox.classList.add("d-none");
      errorBox.textContent = "";
      return;
    }
    errorBox.textContent = msg;
    errorBox.classList.remove("d-none");
  };
  const setInfo = (msg: string): void => {
    if (!msg) {
      infoBox.classList.add("d-none");
      infoBox.textContent = "";
      return;
    }
    infoBox.textContent = msg;
    infoBox.classList.remove("d-none");
  };

  const statusText = el("span", {
    className: "small fw-semibold",
    text: "Discovering OAuth 2.1 metadata and registering client...",
  });
  const statusRow = el("div", { className: "d-flex align-items-center gap-2 mb-3" }, [
    el("span", {
      className: "spinner-border spinner-border-sm text-info flex-shrink-0",
      attrs: { role: "status", "aria-hidden": "true" },
    }),
    statusText,
  ]);

  const authUrlInput = el("input", {
    id: "mcp-oauth-auth-url",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace mb-2",
    attrs: { type: "text", readonly: "readonly", "aria-label": "Authorization URL" },
  });

  const openBrowserBtn = btn("Open in Browser", "btn btn-sm btn-primary", () => {
    if (!authUrlInput.value) return;
    setError("");
    void rpc.openExternalURL(authUrlInput.value).catch((err) => {
      setInfo(`Could not launch browser automatically (${formatError(err)}). Copy the link below into your browser.`);
    });
  });
  openBrowserBtn.id = "mcp-oauth-open-btn";
  openBrowserBtn.disabled = true;

  const copyLinkBtn = btn("Copy Sign-In Link", "btn btn-sm btn-outline-info", () => {
    if (!authUrlInput.value) return;
    void rpc
      .copyText(authUrlInput.value)
      .then(() => {
        setInfo("Copied authorization link to clipboard.");
      })
      .catch((err) => {
        setError(`Copy failed: ${formatError(err)}`);
      });
  });
  copyLinkBtn.id = "mcp-oauth-copy-btn";
  copyLinkBtn.disabled = true;

  const callbackInput = el("input", {
    id: "mcp-oauth-callback-input",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      placeholder: "http://127.0.0.1:.../callback?code=...&state=...",
      "aria-label": "OAuth callback URL",
    },
  });
  const completeBtn = btn("Complete Sign-In", "btn btn-sm btn-outline-success flex-shrink-0", () => {
    void submitManualCallback();
  });
  completeBtn.id = "mcp-oauth-complete-btn";
  completeBtn.disabled = true;

  callbackInput.addEventListener("keydown", (ev) => {
    if (isIMEComposing(ev)) return;
    if (ev.key === "Enter") {
      ev.preventDefault();
      void submitManualCallback();
    }
  });

  const finishSuccess = async (): Promise<void> => {
    if (settled || cancelled) return;
    settled = true;
    dlg.close();
    const msg = `Signed in to "${serverName}".`;
    onNotify?.(msg, false);
    await onSignedIn(msg);
  };

  const submitManualCallback = async (): Promise<void> => {
    if (completingManual || !activeFlowId || settled) return;
    const rawCb = callbackInput.value.trim();
    if (!rawCb) {
      setError("Paste the full http://127.0.0.1 callback URL from your browser address bar.");
      callbackInput.focus();
      return;
    }
    completingManual = true;
    completeBtn.disabled = true;
    completeBtn.textContent = "Completing...";
    setError("");
    try {
      await rpc.mcpOAuthComplete(sessionId, activeFlowId, rawCb);
      await finishSuccess();
    } catch (err) {
      completingManual = false;
      completeBtn.textContent = "Complete Sign-In";
      // The loopback wait may have failed while this paste was in flight; a
      // settled flow is dead server-side, so leave the controls locked.
      if (!settled) {
        completeBtn.disabled = false;
      }
      setError(formatError(err));
    }
  };

  const remoteDetails = el("details", { className: "mt-3 border border-secondary rounded p-2" }, [
    el("summary", {
      className: "small text-secondary fw-semibold",
      text: "Remote SSH host or browser did not redirect? Paste callback URL",
    }),
    el("p", {
      className: "small text-secondary mt-2 mb-2",
      text: "After approving in your browser, if 127.0.0.1 cannot reach a remote host directly, copy the full callback URL from your browser address bar and paste it here.",
    }),
    el("div", { className: "d-flex align-items-center gap-2" }, [callbackInput, completeBtn]),
  ]);

  const controlsSection = el("div", { className: "d-none" }, [
    el("label", {
      className: "form-label small mb-1 fw-semibold",
      text: "Authorization Link",
      attrs: { for: "mcp-oauth-auth-url" },
    }),
    authUrlInput,
    el("div", { className: "d-flex flex-wrap align-items-center gap-2 mt-2" }, [
      openBrowserBtn,
      copyLinkBtn,
    ]),
    remoteDetails,
  ]);

  bodyEl.append(errorBox, infoBox, statusRow, controlsSection);

  const footerCancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", cancelAndClose);
  footerCancelBtn.id = "mcp-oauth-cancel-btn";
  const footerEl = el("div", { className: "sag-prov-modal-footer" }, [
    el("span", {
      className: "small text-secondary",
      text: "Tokens are stored encrypted in your OS keychain and refresh automatically.",
    }),
    el("div", { className: "d-flex align-items-center gap-2" }, [footerCancelBtn]),
  ]);

  dlg.append(headEl, bodyEl, footerEl);
  dlg.showModal();

  // settleWithError ends the flow after a terminal start or wait failure. The
  // daemon has already discarded the flow, so every control that would act on
  // it is locked and Cancel becomes a plain Close (cancelAndClose skips the
  // cancel RPC once settled).
  const settleWithError = (err: unknown): void => {
    settled = true;
    openBrowserBtn.disabled = true;
    copyLinkBtn.disabled = true;
    callbackInput.disabled = true;
    completeBtn.disabled = true;
    footerCancelBtn.textContent = "Close";
    headCancelBtn.textContent = "Close (Esc)";
    headCancelBtn.setAttribute("aria-label", "Close OAuth sign-in dialog");
    statusRow.classList.add("d-none");
    setError(formatError(err));
  };

  void (async () => {
    let start: MCPOAuthStartResult;
    try {
      start = await rpc.mcpOAuthStart(sessionId, serverName);
    } catch (err) {
      if (cancelled) return;
      settleWithError(err);
      return;
    }
    if (cancelled) {
      void rpc.mcpOAuthCancel(sessionId, start.flowId).catch(() => {});
      return;
    }
    activeFlowId = start.flowId;
    authUrlInput.value = start.authUrl;
    openBrowserBtn.disabled = false;
    copyLinkBtn.disabled = false;
    completeBtn.disabled = false;
    controlsSection.classList.remove("d-none");
    statusText.textContent = "Waiting for authorization in your browser...";

    void rpc.openExternalURL(start.authUrl).catch((err) => {
      if (!cancelled && !settled) {
        setInfo(`Browser did not open automatically (${formatError(err)}). Click Copy Sign-In Link and open it in your browser.`);
      }
    });

    try {
      await rpc.mcpOAuthWait(sessionId, start.flowId);
      await finishSuccess();
    } catch (err) {
      if (cancelled || settled) return;
      settleWithError(err);
    }
  })();
}

interface OpenMCPServerModalOptions {
  sessionId: string;
  projectAvailable: boolean;
  initialScope: "global" | "project";
  existingServer?: MCPServerItem;
  onSaved: (savedName: string, message: string) => Promise<void>;
  onStartOAuth?: (serverName: string) => void;
}

/**
 * Opens a stacked <dialog> modal for adding or editing an MCP server.
 * Switching scope or encountering a validation/RPC error updates the modal in
 * place without clearing any typed form fields.
 */
function openMCPServerModal(opts: OpenMCPServerModalOptions): void {
  const { sessionId, projectAvailable, existingServer, onSaved, onStartOAuth } = opts;
  const isNew = existingServer === undefined;
  const originalName = existingServer?.name ?? "";
  const initialForm: MCPServerForm = existingServer?.form
    ? { ...existingServer.form }
    : existingServer
      ? { name: existingServer.name, transport: existingServer.transport || "stdio" }
      : { name: "", transport: "stdio" };
  const hasBearerToken = Boolean(existingServer?.hasBearerToken);
  const hasOAuthToken = Boolean(existingServer?.hasOAuthToken);
  const hasOAuthClientSecret = Boolean(existingServer?.hasOAuthClientSecret);

  const initialScope: "global" | "project" = projectAvailable ? opts.initialScope : "global";
  let scope: "global" | "project" = initialScope;
  let dirty = false;
  let saving = false;
  let closingConfirmed = false;
  // Sign-in runs against the SAVED server config, so the button is only
  // offered for saved http/sse servers and goes inert once the form diverges.
  let oauthSignInBtn: HTMLButtonElement | null = null;

  const syncOAuthSignInBtn = (): void => {
    if (!oauthSignInBtn) return;
    oauthSignInBtn.disabled = saving || dirty;
    oauthSignInBtn.title = dirty ? OAUTH_SIGN_IN_DIRTY_TITLE : "";
  };

  const markDirty = (): void => {
    dirty = true;
    syncOAuthSignInBtn();
  };

  const dlg = el("dialog", {
    className: "sag-dialog-prov shadow-lg",
    attrs: {
      "aria-label": isNew ? "Add MCP Server" : `Edit MCP Server ${originalName}`,
    },
  });
  document.body.appendChild(dlg);
  dlg.addEventListener("close", () => {
    dlg.remove();
  });

  const requestClose = async (): Promise<void> => {
    if (saving) return;
    if (dirty && !closingConfirmed) {
      const discard = await confirmAction({
        title: "Discard unsaved changes?",
        body: "You have unsaved MCP server changes. Discard them and close?",
        confirmLabel: "Discard",
        danger: true,
      });
      if (!discard) return;
    }
    closingConfirmed = true;
    dlg.close();
  };

  dlg.addEventListener("cancel", (ev) => {
    if (saving) {
      ev.preventDefault();
      return;
    }
    if (dirty && !closingConfirmed) {
      ev.preventDefault();
      void requestClose();
    }
  });

  // Header
  const headEl = el("div", { className: "sag-prov-modal-head" });
  const titleWrap = el("div", { className: "sag-prov-modal-title-wrap" }, [
    el("h3", {
      className: "h6 mb-0 fw-semibold",
      text: isNew ? "Add MCP Server" : `Edit MCP Server: ${originalName}`,
    }),
  ]);

  const headRightControls: HTMLElement[] = [];
  let globalScopeBtn: HTMLButtonElement | null = null;
  let projectScopeBtn: HTMLButtonElement | null = null;

  const syncVisibility = (): void => {
    const isStdio = transportSel.value === "stdio";
    cmdWrap.classList.toggle("d-none", !isStdio);
    argsWrap.classList.toggle("d-none", !isStdio);
    envEditor.el.classList.toggle("d-none", !isStdio);
    runsOnWrap.classList.toggle("d-none", !(isStdio && scope === "global"));
    urlWrap.classList.toggle("d-none", isStdio);
    headersEditor.el.classList.toggle("d-none", isStdio);
    credentialsSection.classList.toggle("d-none", isStdio);
  };

  if (projectAvailable) {
    const setScope = (next: "global" | "project"): void => {
      if (scope === next || saving) return;
      scope = next;
      globalScopeBtn?.setAttribute("aria-pressed", scope === "global" ? "true" : "false");
      projectScopeBtn?.setAttribute("aria-pressed", scope === "project" ? "true" : "false");
      markDirty();
      syncVisibility();
    };
    globalScopeBtn = btn(
      "Global",
      "sag-prov-scope-btn",
      () => setScope("global"),
      { "aria-pressed": scope === "global" ? "true" : "false" },
    );
    projectScopeBtn = btn(
      "Project",
      "sag-prov-scope-btn",
      () => setScope("project"),
      { "aria-pressed": scope === "project" ? "true" : "false" },
    );
    headRightControls.push(
      el(
        "div",
        { className: "sag-prov-scope-seg", attrs: { role: "group", "aria-label": "Server scope" } },
        [globalScopeBtn, projectScopeBtn],
      ),
    );
  }

  const closeHeadBtn = btn(
    "Close (Esc)",
    "btn btn-sm btn-outline-secondary py-0",
    () => {
      void requestClose();
    },
    { "aria-label": "Close MCP server dialog" },
  );
  headRightControls.push(closeHeadBtn);
  headEl.append(titleWrap, el("div", { className: "d-flex align-items-center gap-2" }, headRightControls));

  // Body
  const bodyEl = el("div", { className: "sag-prov-modal-body" });
  const errorBox = el("div", {
    className: "alert alert-danger py-2 px-3 small mb-3 d-none",
    attrs: { role: "alert" },
  });
  const setModalError = (msg: string): void => {
    if (!msg) {
      errorBox.classList.add("d-none");
      errorBox.textContent = "";
      return;
    }
    errorBox.textContent = msg;
    errorBox.classList.remove("d-none");
  };

  // --- Connection Section ---
  const nameInput = el("input", {
    id: "mcp-modal-name",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: { type: "text", placeholder: "filesystem" },
  });
  nameInput.value = initialForm.name;
  nameInput.addEventListener("input", markDirty);
  const nameWrap = el("div", undefined, [
    el("label", { className: "form-label small mb-1 fw-semibold", text: "Server Name", attrs: { for: "mcp-modal-name" } }),
    nameInput,
  ]);

  const transportSel = el(
    "select",
    {
      id: "mcp-modal-transport",
      className: "form-select form-select-sm bg-black text-light border-secondary",
    },
    ["stdio", "http", "sse"].map((t) =>
      el("option", {
        text: t,
        attrs: { value: t, ...(initialForm.transport === t ? { selected: "selected" } : {}) },
      }),
    ),
  );
  transportSel.value = initialForm.transport || "stdio";
  transportSel.addEventListener("change", () => {
    markDirty();
    syncVisibility();
  });
  const transportWrap = el("div", undefined, [
    el("label", { className: "form-label small mb-1 fw-semibold", text: "Transport", attrs: { for: "mcp-modal-transport" } }),
    transportSel,
  ]);

  const cmdInput = el("input", {
    id: "mcp-modal-cmd",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: { type: "text", placeholder: "npx" },
  });
  cmdInput.value = initialForm.command ?? "";
  cmdInput.addEventListener("input", markDirty);
  const cmdWrap = el("div", undefined, [
    el("label", { className: "form-label small mb-1 fw-semibold", text: "Command (stdio)", attrs: { for: "mcp-modal-cmd" } }),
    cmdInput,
  ]);

  const argsInput = el("input", {
    id: "mcp-modal-args",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: { type: "text", placeholder: "-y @modelcontextprotocol/server-filesystem ." },
  });
  argsInput.value = initialForm.args ?? "";
  argsInput.addEventListener("input", markDirty);
  const argsWrap = el("div", undefined, [
    el("label", { className: "form-label small mb-1 fw-semibold", text: "Args (space-separated)", attrs: { for: "mcp-modal-args" } }),
    argsInput,
  ]);

  const runsOnSel = el(
    "select",
    {
      id: "mcp-modal-runson",
      className: "form-select form-select-sm bg-black text-light border-secondary",
    },
    [
      el("option", {
        text: "client (local machine, default)",
        attrs: { value: "client", ...((initialForm.runsOn || "client") !== "host" ? { selected: "selected" } : {}) },
      }),
      el("option", {
        text: "host (remote SSH host)",
        attrs: { value: "host", ...(initialForm.runsOn === "host" ? { selected: "selected" } : {}) },
      }),
    ],
  );
  runsOnSel.value = initialForm.runsOn === "host" ? "host" : "client";
  runsOnSel.addEventListener("change", markDirty);
  const runsOnWrap = el("div", { className: "sag-prov-field-full" }, [
    el("label", {
      className: "form-label small mb-1 fw-semibold",
      text: "Runs On (SSH stdio, global scope only)",
      attrs: { for: "mcp-modal-runson" },
    }),
    runsOnSel,
  ]);

  const envEditor = createKVEditor({
    idPrefix: "mcp-modal-env",
    label: "Environment Variables",
    keyPlaceholder: "ENV_VAR",
    valuePlaceholder: "value",
    initialRaw: initialForm.env ?? "",
    onDirty: markDirty,
  });

  const urlInput = el("input", {
    id: "mcp-modal-url",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: { type: "url", placeholder: "https://example.com/mcp" },
  });
  urlInput.value = initialForm.url ?? "";
  urlInput.addEventListener("input", markDirty);
  const urlWrap = el("div", { className: "sag-prov-field-full" }, [
    el("label", { className: "form-label small mb-1 fw-semibold", text: "URL (http/sse)", attrs: { for: "mcp-modal-url" } }),
    urlInput,
  ]);

  const headersEditor = createKVEditor({
    idPrefix: "mcp-modal-headers",
    label: "HTTP Headers",
    keyPlaceholder: "Header-Name",
    valuePlaceholder: "Header value",
    initialRaw: initialForm.headers ?? "",
    onDirty: markDirty,
  });

  const connectionSection = el("section", { className: "mb-4" }, [
    el("h4", { className: "h6 text-info mb-2", text: "Connection" }),
    el("div", { className: "sag-prov-field-grid" }, [
      nameWrap,
      transportWrap,
      cmdWrap,
      argsWrap,
      runsOnWrap,
      envEditor.el,
      urlWrap,
      headersEditor.el,
    ]),
  ]);

  // --- Credentials Section (http/sse) ---
  const bearerInput = el("input", {
    id: "mcp-modal-bearer",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "password",
      placeholder: hasBearerToken
        ? "Leave blank to keep stored bearer token"
        : "Optional bearer token",
      autocomplete: "off",
    },
  });
  bearerInput.addEventListener("input", markDirty);

  let clearBearerCb: HTMLInputElement | null = null;
  const clearBearerWrapChildren: HTMLElement[] = [];
  if (hasBearerToken) {
    clearBearerCb = el("input", {
      id: "mcp-modal-clear-bearer",
      className: "form-check-input me-2",
      attrs: { type: "checkbox" },
    });
    clearBearerCb.addEventListener("change", () => {
      const clearing = Boolean(clearBearerCb?.checked);
      bearerInput.disabled = clearing;
      if (clearing) {
        bearerInput.value = "";
      }
      markDirty();
    });
    clearBearerWrapChildren.push(
      el("div", { className: "form-check mt-2" }, [
        clearBearerCb,
        el("label", {
          className: "form-check-label small text-warning",
          text: "Clear stored bearer token",
          attrs: { for: "mcp-modal-clear-bearer" },
        }),
      ]),
    );
  }

  const oauthClientIdInput = el("input", {
    id: "mcp-modal-oauth-client-id",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      placeholder: "Leave blank for automatic Dynamic Client Registration",
    },
  });
  oauthClientIdInput.value = initialForm.oauthClientId ?? "";
  oauthClientIdInput.addEventListener("input", markDirty);

  const oauthClientSecretInput = el("input", {
    id: "mcp-modal-oauth-client-secret",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "password",
      placeholder: hasOAuthClientSecret
        ? "Leave blank to keep stored client secret"
        : "Optional pre-registered OAuth client secret",
      autocomplete: "off",
    },
  });
  oauthClientSecretInput.addEventListener("input", markDirty);

  let clearOAuthSecretCb: HTMLInputElement | null = null;
  const clearOAuthSecretChildren: HTMLElement[] = [];
  if (hasOAuthClientSecret) {
    clearOAuthSecretCb = el("input", {
      id: "mcp-modal-clear-oauth-secret",
      className: "form-check-input me-2",
      attrs: { type: "checkbox" },
    });
    clearOAuthSecretCb.addEventListener("change", () => {
      const clearing = Boolean(clearOAuthSecretCb?.checked);
      oauthClientSecretInput.disabled = clearing;
      if (clearing) {
        oauthClientSecretInput.value = "";
      }
      markDirty();
    });
    clearOAuthSecretChildren.push(
      el("div", { className: "form-check mt-2" }, [
        clearOAuthSecretCb,
        el("label", {
          className: "form-check-label small text-warning",
          text: "Clear stored OAuth client secret",
          attrs: { for: "mcp-modal-clear-oauth-secret" },
        }),
      ]),
    );
  }

  const oauthScopesInput = el("input", {
    id: "mcp-modal-oauth-scopes",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      placeholder: "Leave blank to use scopes advertised by server",
    },
  });
  oauthScopesInput.value = initialForm.oauthScopes ?? "";
  oauthScopesInput.addEventListener("input", markDirty);

  const oauthPortInput = el("input", {
    id: "mcp-modal-oauth-port",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "number",
      min: "0",
      max: "65535",
      placeholder: "Automatic ephemeral port (recommended)",
    },
  });
  oauthPortInput.value = initialForm.oauthRedirectPort ?? "";
  oauthPortInput.addEventListener("input", markDirty);

  const oauthCimdInput = el("input", {
    id: "mcp-modal-oauth-cimd",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "url",
      placeholder: "https://example.com/oauth/client-metadata.json",
    },
  });
  oauthCimdInput.value = initialForm.oauthClientMetadataUrl ?? "";
  oauthCimdInput.addEventListener("input", markDirty);

  const hasExistingOAuthOverrides = Boolean(
    (initialForm.oauthClientId ?? "").trim() ||
      (initialForm.oauthScopes ?? "").trim() ||
      (initialForm.oauthRedirectPort ?? "").trim() ||
      (initialForm.oauthClientMetadataUrl ?? "").trim() ||
      hasOAuthClientSecret,
  );
  const advancedOAuthDetails = el(
    "details",
    {
      className: "mt-3 border border-secondary rounded p-2",
      ...(hasExistingOAuthOverrides ? { attrs: { open: "open" } } : {}),
    },
    [
      el("summary", {
        className: "small text-secondary fw-semibold",
        text: "Advanced OAuth 2.1 Settings (Optional)",
      }),
      el("p", {
        className: "small text-secondary mt-2 mb-2",
        text: "Most OAuth MCP servers (such as ClickUp) register automatically via Dynamic Client Registration and need none of these fields.",
      }),
      el("div", { className: "sag-prov-field-grid" }, [
        el("div", undefined, [
          el("label", {
            className: "form-label small mb-1 fw-semibold",
            text: "OAuth Client ID",
            attrs: { for: "mcp-modal-oauth-client-id" },
          }),
          oauthClientIdInput,
        ]),
        el("div", undefined, [
          el("label", {
            className: "form-label small mb-1 fw-semibold",
            text: "OAuth Scopes",
            attrs: { for: "mcp-modal-oauth-scopes" },
          }),
          oauthScopesInput,
        ]),
        el("div", undefined, [
          el("label", {
            className: "form-label small mb-1 fw-semibold",
            text: "OAuth Client Secret (write-only)",
            attrs: { for: "mcp-modal-oauth-client-secret" },
          }),
          oauthClientSecretInput,
          ...clearOAuthSecretChildren,
        ]),
        el("div", undefined, [
          el("label", {
            className: "form-label small mb-1 fw-semibold",
            text: "Fixed Redirect Port",
            attrs: { for: "mcp-modal-oauth-port" },
          }),
          oauthPortInput,
        ]),
        el("div", { className: "sag-prov-field-full" }, [
          el("label", {
            className: "form-label small mb-1 fw-semibold",
            text: "Client Metadata URL (CIMD, https://)",
            attrs: { for: "mcp-modal-oauth-cimd" },
          }),
          oauthCimdInput,
        ]),
      ]),
    ],
  );

  const credHeaderBadges: HTMLElement[] = [
    el("h4", { className: "h6 text-info mb-0", text: "Credentials" }),
  ];
  if (hasOAuthToken) {
    credHeaderBadges.push(
      el("span", { className: "badge text-bg-primary", text: "OAuth signed in" }),
    );
  }
  credHeaderBadges.push(
    el("span", {
      className: hasBearerToken ? "badge text-bg-info" : "badge text-bg-secondary",
      text: hasBearerToken ? "Bearer token in keychain" : "No static bearer token",
    }),
  );
  const savedTransport = (existingServer?.transport || existingServer?.form?.transport || "")
    .trim()
    .toLowerCase();
  const savedSupportsOAuth = savedTransport === "http" || savedTransport === "sse";
  if (!isNew && onStartOAuth && savedSupportsOAuth) {
    const signInBtn = btn(
      hasOAuthToken ? "Re-authenticate OAuth" : "Sign In with OAuth",
      "btn btn-sm btn-outline-primary py-0 ms-auto",
      () => {
        if (saving || dirty) return;
        closingConfirmed = true;
        dlg.close();
        onStartOAuth(originalName);
      },
    );
    signInBtn.id = "mcp-modal-oauth-signin";
    oauthSignInBtn = signInBtn;
    credHeaderBadges.push(signInBtn);
  }

  const credentialsSection = el("section", { className: "mb-4" }, [
    el("div", { className: "d-flex flex-wrap align-items-center gap-2 mb-2" }, credHeaderBadges),
    el("div", { className: "mb-2" }, [
      el("label", {
        className: "form-label small mb-1 fw-semibold",
        text: "Bearer Token (optional, leave blank for OAuth servers)",
        attrs: { for: "mcp-modal-bearer" },
      }),
      bearerInput,
      ...clearBearerWrapChildren,
    ]),
    el("p", {
      className: "small text-secondary mb-0",
      text: "Servers using OAuth 2.1 prompt for browser sign-in automatically after saving. Static Authorization and X-API-Key headers are stored in your OS keychain as ${secret:...}.",
    }),
    advancedOAuthDetails,
  ]);

  // --- Behavior Section ---
  const timeoutInput = el("input", {
    id: "mcp-modal-timeout",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: { type: "number", min: "0", step: "1000", placeholder: "30000" },
  });
  timeoutInput.value = initialForm.timeout ?? "";
  timeoutInput.addEventListener("input", markDirty);
  const timeoutWrap = el("div", undefined, [
    el("label", { className: "form-label small mb-1 fw-semibold", text: "Timeout (ms)", attrs: { for: "mcp-modal-timeout" } }),
    timeoutInput,
  ]);

  const descInput = el("input", {
    id: "mcp-modal-desc",
    className: "form-control form-control-sm bg-black text-light border-secondary",
    attrs: { type: "text", placeholder: "Short description of this server" },
  });
  descInput.value = initialForm.description ?? "";
  descInput.addEventListener("input", markDirty);
  const descWrap = el("div", undefined, [
    el("label", { className: "form-label small mb-1 fw-semibold", text: "Description", attrs: { for: "mcp-modal-desc" } }),
    descInput,
  ]);

  const trustCb = el("input", {
    id: "mcp-modal-trust",
    className: "form-check-input me-2",
    attrs: { type: "checkbox" },
  });
  trustCb.checked = Boolean(initialForm.trust);
  const trustCallout = el("div", {
    className: trustCb.checked
      ? "alert alert-warning py-2 px-3 small mt-2 mb-2"
      : "small text-secondary mt-1 mb-2",
    text: "Trusting a server skips tool confirmation prompts for all tools it provides. Only enable this for servers you control.",
  });
  trustCb.addEventListener("change", () => {
    trustCallout.className = trustCb.checked
      ? "alert alert-warning py-2 px-3 small mt-2 mb-2"
      : "small text-secondary mt-1 mb-2";
    markDirty();
  });

  const disabledCb = el("input", {
    id: "mcp-modal-disabled",
    className: "form-check-input me-2",
    attrs: { type: "checkbox" },
  });
  disabledCb.checked = Boolean(initialForm.disabled);
  disabledCb.addEventListener("change", markDirty);

  const readOnlyInput = el("input", {
    id: "mcp-modal-readonly",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      placeholder: "e.g. *_get_*, *_list_*, *_print_*, *_search_*",
    },
  });
  readOnlyInput.value = initialForm.readOnlyTools ?? "";
  readOnlyInput.addEventListener("input", markDirty);

  const commonReadOnlyPatterns = [
    "*_get_*",
    "*_list_*",
    "*_print_*",
    "*_search_*",
    "*_read_*",
    "*_info",
    "*_status",
  ];
  const addCommonPatternsBtn = btn(
    "+ Common read-only patterns",
    "btn btn-sm btn-outline-info py-0",
    () => {
      const existing = readOnlyInput.value
        .split(/[,\n\r]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      const merged = [...existing];
      for (const pat of commonReadOnlyPatterns) {
        if (!merged.includes(pat)) merged.push(pat);
      }
      readOnlyInput.value = merged.join(", ");
      markDirty();
      readOnlyInput.focus();
    },
  );

  const behaviorSection = el("section", { className: "mb-1" }, [
    el("h4", { className: "h6 text-info mb-2", text: "Behavior" }),
    el("div", { className: "sag-prov-field-grid mb-3" }, [timeoutWrap, descWrap]),
    el("div", { className: "mb-3" }, [
      el("div", { className: "d-flex justify-content-between align-items-center mb-1 gap-2" }, [
        el("label", {
          className: "form-label small mb-0 fw-semibold",
          text: "Read-Only Tool Patterns (comma-separated names or globs)",
          attrs: { for: "mcp-modal-readonly" },
        }),
        addCommonPatternsBtn,
      ]),
      readOnlyInput,
      el("div", {
        className: "small text-secondary mt-1",
        text: "Tools matching these exact names or glob patterns are allowed in Plan, Ask, and /readonly modes.",
      }),
    ]),
    el("div", { className: "form-check" }, [
      trustCb,
      el("label", {
        className: "form-check-label small fw-semibold",
        text: "Trust server (auto-approve tool calls)",
        attrs: { for: "mcp-modal-trust" },
      }),
    ]),
    trustCallout,
    el("div", { className: "form-check mt-2" }, [
      disabledCb,
      el("label", {
        className: "form-check-label small",
        text: "Disabled (keep settings without connecting)",
        attrs: { for: "mcp-modal-disabled" },
      }),
    ]),
  ]);

  bodyEl.append(errorBox, connectionSection, credentialsSection, behaviorSection);

  // Footer
  const footerEl = el("div", { className: "sag-prov-modal-footer" });
  const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
    void requestClose();
  });
  const saveBtn = btn("Save Server", "btn btn-sm btn-primary", () => {
    void handleSave();
  });

  const handleSave = async (): Promise<void> => {
    if (saving) return;
    setModalError("");

    const name = nameInput.value.trim();
    const transport = transportSel.value;
    const isStdio = transport === "stdio";
    const command = cmdInput.value.trim();
    const url = urlInput.value.trim();
    const timeoutRaw = timeoutInput.value.trim();

    if (!name) {
      setModalError("Server name is required.");
      nameInput.focus();
      return;
    }
    if (isStdio && !command) {
      setModalError("Command is required for stdio transport.");
      cmdInput.focus();
      return;
    }
    if (!isStdio && !url) {
      setModalError(`URL is required for ${transport} transport.`);
      urlInput.focus();
      return;
    }
    if (timeoutRaw !== "" && (!/^\d+$/.test(timeoutRaw) || Number(timeoutRaw) < 0)) {
      setModalError("Timeout must be a non-negative integer in milliseconds.");
      timeoutInput.focus();
      return;
    }
    if (isStdio) {
      const envErr = validateKVPairs(envEditor.pairs(), "Environment variables");
      if (envErr) {
        setModalError(envErr);
        return;
      }
    } else {
      const headersErr = validateKVPairs(headersEditor.pairs(), "HTTP headers");
      if (headersErr) {
        setModalError(headersErr);
        return;
      }
      const rawRedirectPort = oauthPortInput.value.trim();
      if (
        rawRedirectPort !== "" &&
        (!/^\d+$/.test(rawRedirectPort) || Number(rawRedirectPort) < 0 || Number(rawRedirectPort) > 65535)
      ) {
        setModalError("OAuth redirect port must be an integer between 0 and 65535.");
        advancedOAuthDetails.setAttribute("open", "open");
        oauthPortInput.focus();
        return;
      }
      const rawCimd = oauthCimdInput.value.trim();
      if (rawCimd !== "" && !rawCimd.toLowerCase().startsWith("https://")) {
        setModalError("OAuth Client Metadata URL must start with https://.");
        advancedOAuthDetails.setAttribute("open", "open");
        oauthCimdInput.focus();
        return;
      }
    }

    const shouldClearBearer = !isStdio && Boolean(clearBearerCb?.checked);
    const shouldClearOAuthSecret = !isStdio && Boolean(clearOAuthSecretCb?.checked);
    const form: MCPServerForm = {
      name,
      transport,
      ...(isStdio
        ? {
            command,
            args: argsInput.value.trim(),
            env: envEditor.serialize(),
            ...(scope === "global" ? { runsOn: runsOnSel.value } : {}),
          }
        : {
            url,
            headers: headersEditor.serialize(),
            bearer: shouldClearBearer ? "" : bearerInput.value,
            ...(shouldClearBearer ? { clearBearerToken: true } : {}),
            oauthClientId: oauthClientIdInput.value.trim(),
            oauthClientSecret: shouldClearOAuthSecret ? "" : oauthClientSecretInput.value,
            ...(shouldClearOAuthSecret ? { clearOAuthClientSecret: true } : {}),
            oauthScopes: oauthScopesInput.value.trim(),
            oauthRedirectPort: oauthPortInput.value.trim(),
            oauthClientMetadataUrl: oauthCimdInput.value.trim(),
          }),
      timeout: timeoutRaw,
      description: descInput.value.trim(),
      trust: trustCb.checked,
      disabled: disabledCb.checked,
      readOnlyTools: readOnlyInput.value.trim(),
    };

    saving = true;
    saveBtn.disabled = true;
    cancelBtn.disabled = true;
    closeHeadBtn.disabled = true;
    syncOAuthSignInBtn();
    saveBtn.textContent = "Saving & reconnecting...";

    try {
      await rpc.mcpSave({
        sessionId,
        ...(originalName ? { originalName, originalScope: initialScope } : {}),
        scope,
        ...(shouldClearBearer ? { clearBearerToken: true } : {}),
        form,
      });
      dirty = false;
      closingConfirmed = true;
      dlg.close();
      await onSaved(name, `Saved MCP server "${name}".`);
    } catch (err) {
      setModalError(formatError(err));
      saving = false;
      saveBtn.disabled = false;
      cancelBtn.disabled = false;
      closeHeadBtn.disabled = false;
      saveBtn.textContent = "Save Server";
      syncOAuthSignInBtn();
    }
  };

  footerEl.append(
    el("span", { className: "small text-secondary", text: "Saving reconnects the server to refresh tools." }),
    el("div", { className: "d-flex align-items-center gap-2" }, [cancelBtn, saveBtn]),
  );

  dlg.append(headEl, bodyEl, footerEl);
  syncVisibility();
  dlg.showModal();
  nameInput.focus();
}

async function renderMCPServersSubTab(
  container: HTMLElement,
  sessionId: string,
  callbacks?: MCPToolsCallbacks,
): Promise<void> {
  let lastScope: "global" | "project" = "project";
  let loadSeq = 0;

  const notify = (msg: string, isErr = false): void => {
    callbacks?.onNotify?.(msg, isErr);
  };

  const openSignIn = (serverName: string): void => {
    openMCPOAuthModal({
      sessionId,
      serverName,
      onNotify: notify,
      onSignedIn: async (msg) => {
        const first = await load(msg, false);
        const startSeq = loadSeq;
        // Post-OAuth MCP reconnect runs asynchronously on the daemon
        // (scheduleMCPOAuthReload); poll briefly until the server settles out
        // of auth_required / connecting so tools and Connected badge appear.
        const needsSettle = (res: MCPListResult | null): boolean => {
          const srv = res?.servers.find((s) => s.name === serverName);
          if (!srv || srv.disabled) return false;
          const st = (srv.status ?? "").toLowerCase();
          return isMCPAuthRequired(srv.status) || st === "connecting" || st === "starting";
        };
        let cur = first;
        for (let attempt = 0; attempt < 16 && needsSettle(cur); attempt++) {
          await new Promise((r) => window.setTimeout(r, 250));
          if (loadSeq !== startSeq || !container.isConnected) return;
          cur = await load(msg, false);
        }
      },
    });
  };

  const handleSavedServer = async (savedName: string, msg: string): Promise<void> => {
    notify(msg, false);
    const refreshed = await load(msg, false);
    if (!refreshed) return;
    const savedSrv = refreshed.servers.find((s) => s.name === savedName);
    if (savedSrv && !savedSrv.disabled && isMCPAuthRequired(savedSrv.status)) {
      openSignIn(savedSrv.name);
    }
  };

  const load = async (flash = "", isErr = false): Promise<MCPListResult | null> => {
    const seq = ++loadSeq;
    let data: MCPListResult;
    try {
      data = await rpc.mcpList(sessionId);
    } catch (err) {
      if (seq !== loadSeq) return null;
      clearNode(container);
      const msg = formatError(err);
      container.appendChild(el("div", { className: "alert alert-danger py-2 px-3 small", text: msg }));
      notify(msg, true);
      return null;
    }
    if (seq !== loadSeq) return null;
    if (!data.projectAvailable) {
      lastScope = "global";
    }

    clearNode(container);
    const flashSlot = createFlashSlot();
    if (flash) {
      flashSlot.show(flash, isErr);
    }
    container.appendChild(flashSlot.node);

    const openAdd = (): void => {
      openMCPServerModal({
        sessionId,
        projectAvailable: data.projectAvailable,
        initialScope: lastScope,
        onSaved: handleSavedServer,
      });
    };

    const reloadAllBtn = btn("Reload All Servers", "btn btn-sm btn-outline-info", () => {
      if (reloadAllBtn.disabled) return;
      reloadAllBtn.disabled = true;
      reloadAllBtn.textContent = "Reloading...";
      void rpc
        .mcpReload(sessionId)
        .then((res) => {
          const msg = res.info || "Reloaded MCP servers.";
          notify(msg, false);
          return load(msg, false);
        })
        .catch((err) => {
          const msg = formatError(err);
          flashSlot.show(msg, true);
          notify(msg, true);
          reloadAllBtn.disabled = false;
          reloadAllBtn.textContent = "Reload All Servers";
        });
    });

    container.appendChild(
      el("div", { className: "d-flex flex-wrap justify-content-between align-items-center gap-2 mb-3" }, [
        btn("+ Add MCP Server", "btn btn-sm btn-primary", openAdd),
        reloadAllBtn,
      ]),
    );

    if (data.servers.length === 0) {
      container.appendChild(
        el("div", { className: "sag-prov-empty" }, [
          el("div", { className: "fw-semibold mb-1", text: "No MCP servers configured yet" }),
          el("p", {
            className: "small text-secondary mb-3",
            text: "Connect stdio, HTTP, or SSE servers to expose external tools to the agent.",
          }),
          btn("+ Add MCP Server", "btn btn-sm btn-primary", openAdd),
        ]),
      );
      return data;
    }

    const listEl = el("div", { className: "sag-prov-list" });
    for (const srv of data.servers) {
      const health = classifyMCPServerHealth(srv);
      const isAuthRequired = !srv.disabled && isMCPAuthRequired(srv.status);
      const isHttpOrSse = srv.transport === "http" || srv.transport === "sse";
      const readOnlyLabel = srv.source
        ? srv.source.toLowerCase().includes("read-only")
          ? srv.source
          : `${srv.source} (read-only)`
        : "Read-only";

      const badges: HTMLElement[] = [
        el("span", { className: healthDotClass(health.tone), attrs: { "aria-hidden": "true" } }),
        el("span", { className: "sag-prov-row-name", text: srv.name }),
        el("span", { className: healthBadgeClass(health.tone), text: health.label }),
      ];
      if (srv.hasOAuthToken) {
        badges.push(
          el("span", {
            className: "badge text-bg-primary",
            text: "OAuth",
            title: "Authenticated via MCP OAuth 2.1",
          }),
        );
      }
      if (srv.scope) {
        badges.push(
          el("span", {
            className:
              srv.scope === "project"
                ? "badge text-bg-info"
                : "badge text-bg-dark border border-secondary",
            text: formatScopeLabel(srv.scope),
          }),
        );
      }
      if (srv.form?.trust) {
        badges.push(
          el("span", {
            className: "badge text-bg-warning text-dark",
            text: "Auto-approve",
            title: "Trust is enabled: tool confirmation prompts are skipped for this server.",
          }),
        );
      }

      const toolWord = srv.toolCount === 1 ? "tool" : "tools";
      const metaParts: HTMLElement[] = [
        el("span", {
          className: "font-monospace",
          text: `${srv.transport} · ${srv.toolCount} ${toolWord}`,
        }),
      ];
      if (srv.detail) {
        metaParts.push(
          el("span", {
            className: "font-monospace text-truncate",
            text: srv.detail,
            title: srv.detail,
          }),
        );
      }

      const infoChildren: HTMLElement[] = [
        el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, badges),
        el("div", { className: "sag-prov-row-meta" }, metaParts),
      ];
      const errText = (srv.lastError ?? "").trim();
      if (isAuthRequired) {
        infoChildren.push(
          el("div", {
            className: "small text-warning mt-1",
            text: "Sign in with OAuth to authorize Sagittarius and discover tools.",
          }),
        );
      } else if (errText) {
        infoChildren.push(
          el("div", {
            className: "small text-danger font-monospace mt-1",
            text: errText,
          }),
        );
      }

      const actionButtons: HTMLElement[] = [];
      if (isHttpOrSse && isAuthRequired) {
        actionButtons.push(
          btn("Sign In", "btn btn-sm btn-primary", () => {
            openSignIn(srv.name);
          }),
        );
      }
      if (isHttpOrSse && srv.hasOAuthToken) {
        const signOutBtn = btn("Sign Out", "btn btn-sm btn-outline-secondary", () => {
          if (signOutBtn.disabled) return;
          signOutBtn.disabled = true;
          signOutBtn.textContent = "Signing out...";
          void rpc
            .mcpOAuthLogout(sessionId, srv.name)
            .then(() => {
              const msg = `Signed out of ${srv.name}.`;
              notify(msg, false);
              return load(msg, false);
            })
            .catch((err) => {
              const msg = formatError(err);
              flashSlot.show(msg, true);
              notify(msg, true);
              signOutBtn.disabled = false;
              signOutBtn.textContent = "Sign Out";
            });
        });
        actionButtons.push(signOutBtn);
      }
      if (srv.editable) {
        const toggleBtn = btn(
          srv.disabled ? "Enable" : "Disable",
          srv.disabled ? "btn btn-sm btn-outline-success" : "btn btn-sm btn-outline-warning",
          () => {
            if (toggleBtn.disabled) return;
            toggleBtn.disabled = true;
            toggleBtn.textContent = srv.disabled ? "Enabling..." : "Disabling...";
            void rpc
              .mcpToggle(sessionId, srv.name, !srv.disabled)
              .then(() => {
                const msg = `${srv.disabled ? "Enabled" : "Disabled"} ${srv.name}.`;
                notify(msg, false);
                return load(msg, false);
              })
              .catch((err) => {
                const msg = formatError(err);
                flashSlot.show(msg, true);
                notify(msg, true);
                toggleBtn.disabled = false;
                toggleBtn.textContent = srv.disabled ? "Enable" : "Disable";
              });
          },
        );

        const editBtn = btn("Edit", "btn btn-sm btn-outline-light", () => {
          const initialScope: "global" | "project" =
            srv.scope === "global" || srv.scope === "project" ? srv.scope : lastScope;
          if (srv.scope === "global" || srv.scope === "project") {
            lastScope = srv.scope;
          }
          openMCPServerModal({
            sessionId,
            projectAvailable: data.projectAvailable,
            initialScope,
            existingServer: srv,
            onSaved: handleSavedServer,
            onStartOAuth: openSignIn,
          });
        });

        const removeBtn = btn("Remove", "btn btn-sm btn-outline-danger", () => {
          if (removeBtn.disabled) return;
          void confirmAction({
            title: "Remove MCP server",
            body: `Remove MCP server "${srv.name}" from settings?`,
            confirmLabel: "Remove",
            danger: true,
          }).then((ok) => {
            if (!ok) return;
            removeBtn.disabled = true;
            removeBtn.textContent = "Removing...";
            return rpc
              .mcpRemove(sessionId, srv.name)
              .then(() => {
                const msg = `Removed ${srv.name}.`;
                notify(msg, false);
                return load(msg, false);
              })
              .catch((err) => {
                const msg = formatError(err);
                flashSlot.show(msg, true);
                notify(msg, true);
                removeBtn.disabled = false;
                removeBtn.textContent = "Remove";
              });
          });
        });

        actionButtons.push(toggleBtn, editBtn, removeBtn);
      } else {
        actionButtons.push(el("span", { className: "small text-secondary", text: readOnlyLabel }));
      }

      listEl.appendChild(
        el("div", { className: "sag-prov-row flex-wrap" }, [
          el("div", { className: "sag-prov-row-info flex-grow-1" }, infoChildren),
          el("div", { className: "d-flex align-items-center gap-1 flex-shrink-0" }, actionButtons),
        ]),
      );
    }

    container.appendChild(listEl);
    return data;
  };

  await load();
}

async function renderToolsInventorySubTab(
  container: HTMLElement,
  sessionId: string,
  onManageMCP: () => void,
  callbacks?: MCPToolsCallbacks,
): Promise<void> {
  let query = "";
  let activeChip: ToolsFilterChip = "all";
  let loadSeq = 0;

  const notify = (msg: string, isErr = false): void => {
    callbacks?.onNotify?.(msg, isErr);
  };

  const load = async (flash = "", isErr = false): Promise<void> => {
    const seq = ++loadSeq;
    let data: ToolsListResult;
    try {
      data = await rpc.toolsList(sessionId);
    } catch (err) {
      if (seq !== loadSeq) return;
      clearNode(container);
      const msg = formatError(err);
      container.appendChild(el("div", { className: "alert alert-danger py-2 px-3 small", text: msg }));
      notify(msg, true);
      return;
    }
    if (seq !== loadSeq) return;

    clearNode(container);
    const flashSlot = createFlashSlot();
    if (flash) {
      flashSlot.show(flash, isErr);
    }
    container.appendChild(flashSlot.node);

    const searchId = "mcp-tools-inventory-search";
    const searchInput = el("input", {
      id: searchId,
      className: "form-control form-control-sm bg-dark text-light border-secondary flex-grow-1",
      attrs: {
        type: "search",
        placeholder: "Search built-in and MCP tools...",
      },
    });
    searchInput.value = query;

    const refreshBtn = btn("Refresh Discovery", "btn btn-sm btn-outline-info flex-shrink-0", () => {
      if (refreshBtn.disabled) return;
      refreshBtn.disabled = true;
      refreshBtn.textContent = "Refreshing...";
      void rpc
        .toolsReload(sessionId)
        .then(() => {
          const msg = "Refreshed MCP tool discovery.";
          notify(msg, false);
          return load(msg, false);
        })
        .catch((err) => {
          const msg = formatError(err);
          flashSlot.show(msg, true);
          notify(msg, true);
          refreshBtn.disabled = false;
          refreshBtn.textContent = "Refresh Discovery";
        });
    });

    container.appendChild(
      el("div", { className: "d-flex flex-wrap align-items-center gap-2 mb-3" }, [
        el("label", { className: "visually-hidden", text: "Search tools", attrs: { for: searchId } }),
        searchInput,
        refreshBtn,
      ]),
    );

    const chipDefs: readonly { id: ToolsFilterChip; label: string }[] = [
      { id: "all", label: "All" },
      { id: "enabled", label: "Enabled" },
      { id: "disabled", label: "Disabled" },
      { id: "readonly", label: "Read-Only" },
    ];
    const chipBtns = new Map<ToolsFilterChip, HTMLButtonElement>();
    const chipGroup = el("div", {
      className: "sag-prov-scope-seg mb-3",
      attrs: { role: "group", "aria-label": "Filter tools by status" },
    });
    for (const def of chipDefs) {
      const b = btn(
        def.label,
        "sag-prov-scope-btn",
        () => {
          if (activeChip === def.id) return;
          activeChip = def.id;
          for (const [id, button] of chipBtns) {
            button.setAttribute("aria-pressed", id === activeChip ? "true" : "false");
          }
          renderResults();
        },
        { "aria-pressed": activeChip === def.id ? "true" : "false" },
      );
      chipBtns.set(def.id, b);
      chipGroup.appendChild(b);
    }
    container.appendChild(chipGroup);

    const resultsBox = el("div");
    container.appendChild(resultsBox);

    const formatGroupCount = (group: MCPToolGroup): string => {
      const enabledCount = group.tools.filter((t) => t.enabled).length;
      return `${enabledCount}/${group.tools.length} enabled`;
    };

    const renderResults = (): void => {
      clearNode(resultsBox);
      query = searchInput.value;
      const q = query.trim().toLowerCase();

      // Built-in & Skill Tools (collapsed by default, auto-expanded while searching)
      const matchingBuiltins = data.builtins.filter((b) => {
        if (!q) return true;
        return (
          b.name.toLowerCase().includes(q) ||
          (b.description ?? "").toLowerCase().includes(q) ||
          (b.source ?? "").toLowerCase().includes(q)
        );
      });

      const builtinDetails = el("details", { className: "sag-prov-list mb-3" });
      if (q && matchingBuiltins.length > 0) {
        builtinDetails.open = true;
      }
      const builtinCountText = q
        ? `${matchingBuiltins.length}/${data.builtins.length}`
        : `${data.builtins.length}`;
      const builtinSummary = el("summary", { className: "sag-prov-row" }, [
        el("span", {
          className: "fw-semibold small",
          text: `Built-in & Skill Tools (${builtinCountText})`,
        }),
        el("span", { className: "small text-secondary", text: "Always available" }),
      ]);
      builtinDetails.appendChild(builtinSummary);

      if (matchingBuiltins.length === 0) {
        builtinDetails.appendChild(
          el("div", {
            className: "sag-prov-row small text-secondary",
            text: q ? "No built-in tools match your search." : "No built-in tools registered.",
          }),
        );
      } else {
        for (const b of matchingBuiltins) {
          builtinDetails.appendChild(
            el("div", { className: "sag-prov-row py-2" }, [
              el("div", { className: "sag-prov-row-info" }, [
                el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [
                  el("code", { className: "small text-light", text: b.name }),
                  ...(b.source
                    ? [el("span", { className: "badge text-bg-secondary", text: b.source })]
                    : []),
                ]),
                ...(b.description
                  ? [el("div", { className: "small text-secondary", text: b.description })]
                  : []),
              ]),
            ]),
          );
        }
      }
      resultsBox.appendChild(builtinDetails);

      // MCP Tool Groups
      if (data.servers.length === 0) {
        resultsBox.appendChild(
          el("div", { className: "sag-prov-empty" }, [
            el("div", { className: "fw-semibold mb-1", text: "No MCP servers configured" }),
            el("p", {
              className: "small text-secondary mb-3",
              text: "Add an MCP server to discover and configure external tool permissions.",
            }),
            btn("Manage MCP Servers", "btn btn-sm btn-primary", onManageMCP),
          ]),
        );
        return;
      }

      let visibleGroups = 0;
      for (const group of data.servers) {
        const serverMatches =
          !q ||
          group.server.toLowerCase().includes(q) ||
          (group.scope ?? "").toLowerCase().includes(q);
        const toolQuery = serverMatches ? "" : query;
        const matchingTools = filterToolsByChip(group.tools, activeChip, toolQuery);
        const needsSignIn = isMCPAuthRequired(group.status);
        const hasCallout = needsSignIn || Boolean(group.err);

        if ((q || activeChip !== "all") && matchingTools.length === 0 && !hasCallout) {
          continue;
        }
        visibleGroups++;

        const groupCard = el("section", { className: "sag-prov-list mb-3" });
        const countBadge = el("span", {
          className: "small text-secondary font-monospace flex-shrink-0",
          text: formatGroupCount(group),
        });

        const headerBadges: HTMLElement[] = [
          el("span", { className: "fw-semibold", text: group.server }),
          needsSignIn
            ? el("span", { className: "badge text-bg-warning text-dark", text: MCP_NEEDS_SIGN_IN_LABEL })
            : el("span", {
                className: "badge text-bg-dark border border-secondary",
                text: group.status || "idle",
              }),
        ];
        if (group.scope) {
          headerBadges.push(
            el("span", {
              className:
                group.scope === "project"
                  ? "badge text-bg-info"
                  : "badge text-bg-dark border border-secondary",
              text: formatScopeLabel(group.scope),
            }),
          );
        }
        if (group.trust) {
          headerBadges.push(
            el("span", {
              className: "badge text-bg-warning text-dark",
              text: "Trusted",
              title: "Auto-approve is enabled for this MCP server.",
            }),
          );
        }

        groupCard.appendChild(
          el("div", { className: "sag-prov-row bg-dark" }, [
            el("div", { className: "d-flex flex-wrap align-items-center gap-2 min-w-0" }, headerBadges),
            countBadge,
          ]),
        );

        if (needsSignIn) {
          // auth_required is an expected state, not a failure: point the user
          // at sign-in instead of showing the raw daemon error in red.
          groupCard.appendChild(
            el(
              "div",
              {
                className:
                  "alert alert-warning py-2 px-3 small m-2 mb-0 d-flex flex-wrap align-items-center justify-content-between gap-2",
                attrs: { role: "status" },
              },
              [
                el("span", {
                  text: "Sign in to this server to load its tools.",
                }),
                btn("Open MCP Servers", "btn btn-sm btn-outline-dark py-0", onManageMCP),
              ],
            ),
          );
        } else if (group.err) {
          groupCard.appendChild(
            el("div", {
              className: "alert alert-danger py-2 px-3 small m-2 mb-0",
              attrs: { role: "alert" },
              text: group.err,
            }),
          );
        }

        if (matchingTools.length === 0 && !hasCallout) {
          groupCard.appendChild(
            el("div", {
              className: "sag-prov-row py-2 small text-secondary",
              text: "No tools discovered on this server.",
            }),
          );
        }

        for (const tool of matchingTools) {
          const enableBtn = btn(
            tool.enabled ? "Enabled" : "Disabled",
            tool.enabled ? "btn btn-sm btn-success py-0" : "btn btn-sm btn-outline-secondary py-0",
            () => {
              if (enableBtn.disabled) return;
              const nextEnabled = !tool.enabled;
              enableBtn.disabled = true;
              enableBtn.textContent = "Saving...";
              void rpc
                .toolsToggle({
                  sessionId,
                  server: group.server,
                  tool: tool.name,
                  enabled: nextEnabled,
                })
                .then(() => {
                  tool.enabled = nextEnabled;
                  enableBtn.textContent = tool.enabled ? "Enabled" : "Disabled";
                  enableBtn.className = tool.enabled
                    ? "btn btn-sm btn-success py-0"
                    : "btn btn-sm btn-outline-secondary py-0";
                  countBadge.textContent = formatGroupCount(group);
                  enableBtn.disabled = false;
                })
                .catch((err) => {
                  const msg = formatError(err);
                  flashSlot.show(msg, true);
                  notify(msg, true);
                  enableBtn.textContent = tool.enabled ? "Enabled" : "Disabled";
                  enableBtn.className = tool.enabled
                    ? "btn btn-sm btn-success py-0"
                    : "btn btn-sm btn-outline-secondary py-0";
                  enableBtn.disabled = false;
                });
            },
          );

          let roControl: HTMLButtonElement;
          if (tool.readOnlyFromHint) {
            roControl = el("button", {
              className: "btn btn-sm btn-outline-info py-0",
              text: "Declared RO",
              title:
                "Server declares readOnlyHint on a trusted server; automatically allowed in ask, plan, and /readonly.",
              attrs: { type: "button", disabled: "disabled" },
            });
            roControl.disabled = true;
          } else if (tool.readOnlyFromPattern) {
            roControl = el("button", {
              className: "btn btn-sm btn-outline-info py-0",
              text: "Pattern RO",
              title:
                "Matched by a readOnlyTools glob pattern on this server; edit in Settings → MCP Servers.",
              attrs: { type: "button", disabled: "disabled" },
            });
            roControl.disabled = true;
          } else {
            roControl = btn(
              tool.readOnly ? "Read-Only" : "Read/Write",
              tool.readOnly ? "btn btn-sm btn-outline-info py-0" : "btn btn-sm btn-outline-secondary py-0",
              () => {
                if (roControl.disabled) return;
                const nextReadOnly = !tool.readOnly;
                roControl.disabled = true;
                roControl.textContent = "Reloading...";
                void rpc
                  .toolsToggle({
                    sessionId,
                    server: group.server,
                    tool: tool.name,
                    readOnly: nextReadOnly,
                  })
                  .then(() => {
                    tool.readOnly = nextReadOnly;
                    roControl.textContent = tool.readOnly ? "Read-Only" : "Read/Write";
                    roControl.className = tool.readOnly
                      ? "btn btn-sm btn-outline-info py-0"
                      : "btn btn-sm btn-outline-secondary py-0";
                    roControl.disabled = false;
                  })
                  .catch((err) => {
                    const msg = formatError(err);
                    flashSlot.show(msg, true);
                    notify(msg, true);
                    roControl.textContent = tool.readOnly ? "Read-Only" : "Read/Write";
                    roControl.className = tool.readOnly
                      ? "btn btn-sm btn-outline-info py-0"
                      : "btn btn-sm btn-outline-secondary py-0";
                    roControl.disabled = false;
                  });
              },
            );
          }

          groupCard.appendChild(
            el("div", { className: "sag-prov-row py-2" }, [
              el("div", { className: "sag-prov-row-info flex-grow-1" }, [
                el("code", { className: "small text-light", text: tool.name }),
                ...(tool.description
                  ? [
                      el("div", {
                        className: "small text-secondary text-truncate",
                        text: tool.description,
                        title: tool.description,
                      }),
                    ]
                  : []),
              ]),
              el("div", { className: "d-flex align-items-center gap-1 flex-shrink-0" }, [
                enableBtn,
                roControl,
              ]),
            ]),
          );
        }

        resultsBox.appendChild(groupCard);
      }

      if (visibleGroups === 0) {
        resultsBox.appendChild(
          el("div", {
            className: "sag-prov-empty small text-secondary",
            text: "No MCP tools match the current filter.",
          }),
        );
      }
    };

    searchInput.addEventListener("input", renderResults);
    renderResults();
  };

  await load();
}

interface SearchableSkill {
  name: string;
  description: string;
  source: string;
  raw: SkillInfoItem;
}

interface SearchableAgent {
  name: string;
  description: string;
  source: string;
  raw: AgentInfoItem;
}

async function renderSkillsAndAgentsSubTab(
  container: HTMLElement,
  sessionId: string,
  callbacks?: MCPToolsCallbacks,
): Promise<void> {
  let query = "";
  let loadSeq = 0;

  const notify = (msg: string, isErr = false): void => {
    callbacks?.onNotify?.(msg, isErr);
  };

  const load = async (flash = "", isErr = false): Promise<void> => {
    const seq = ++loadSeq;
    let data: CatalogGetResult;
    try {
      data = await rpc.catalogGet(sessionId);
    } catch (err) {
      if (seq !== loadSeq) return;
      clearNode(container);
      const msg = formatError(err);
      container.appendChild(el("div", { className: "alert alert-danger py-2 px-3 small", text: msg }));
      notify(msg, true);
      return;
    }
    if (seq !== loadSeq) return;

    clearNode(container);
    const flashSlot = createFlashSlot();
    if (flash) {
      flashSlot.show(flash, isErr);
    }
    container.appendChild(flashSlot.node);

    const searchId = "mcp-skills-agents-search";
    const searchInput = el("input", {
      id: searchId,
      className: "form-control form-control-sm bg-dark text-light border-secondary flex-grow-1",
      attrs: {
        type: "search",
        placeholder: "Search skills and subagent definitions...",
      },
    });
    searchInput.value = query;

    const reloadSkillsBtn = btn("Reload Skills", "btn btn-sm btn-outline-info flex-shrink-0", () => {
      if (reloadSkillsBtn.disabled) return;
      reloadSkillsBtn.disabled = true;
      reloadSkillsBtn.textContent = "Reloading...";
      void rpc
        .catalogReload(sessionId, "skills")
        .then((res) => {
          const msg = res.info || "Reloaded skills.";
          notify(msg, false);
          return load(msg, false);
        })
        .catch((err) => {
          const msg = formatError(err);
          flashSlot.show(msg, true);
          notify(msg, true);
          reloadSkillsBtn.disabled = false;
          reloadSkillsBtn.textContent = "Reload Skills";
        });
    });

    const reloadAgentsBtn = btn("Reload Agents", "btn btn-sm btn-outline-info flex-shrink-0", () => {
      if (reloadAgentsBtn.disabled) return;
      reloadAgentsBtn.disabled = true;
      reloadAgentsBtn.textContent = "Reloading...";
      void rpc
        .catalogReload(sessionId, "agents")
        .then((res) => {
          const msg = res.info || "Reloaded local agents.";
          notify(msg, false);
          return load(msg, false);
        })
        .catch((err) => {
          const msg = formatError(err);
          flashSlot.show(msg, true);
          notify(msg, true);
          reloadAgentsBtn.disabled = false;
          reloadAgentsBtn.textContent = "Reload Agents";
        });
    });

    container.appendChild(
      el("div", { className: "d-flex flex-wrap align-items-center gap-2 mb-3" }, [
        el("label", {
          className: "visually-hidden",
          text: "Search skills and agents",
          attrs: { for: searchId },
        }),
        searchInput,
        reloadSkillsBtn,
        reloadAgentsBtn,
      ]),
    );

    const resultsBox = el("div");
    container.appendChild(resultsBox);

    const searchableSkills: SearchableSkill[] = data.skills.map((raw) => ({
      name: raw.name,
      description: raw.description ?? "",
      source: [raw.location, raw.extensionName].filter(Boolean).join(" "),
      raw,
    }));
    const searchableAgents: SearchableAgent[] = data.agents.map((raw) => ({
      name: raw.name,
      description: [raw.displayName, raw.description].filter(Boolean).join(" "),
      source: [raw.kind, raw.location].filter(Boolean).join(" "),
      raw,
    }));

    const renderFiltered = (): void => {
      clearNode(resultsBox);
      query = searchInput.value;
      const hasQuery = query.trim() !== "";

      const matchedSkills = filterSkillsAndAgents(searchableSkills, query);
      const matchedAgents = filterSkillsAndAgents(searchableAgents, query);

      const skillsCountLabel = hasQuery
        ? `${matchedSkills.length}/${data.skills.length}`
        : `${data.skills.length}`;
      resultsBox.appendChild(
        el("h4", {
          className: "h6 text-info mb-2",
          text: `Skills (${skillsCountLabel})${data.skillsEnabled ? "" : " - disabled in settings"}`,
        }),
      );

      if (matchedSkills.length === 0) {
        resultsBox.appendChild(
          el("div", {
            className: "sag-prov-empty small text-secondary mb-3",
            text: hasQuery ? "No skills match your search." : "No skills discovered.",
          }),
        );
      } else {
        const skList = el("div", { className: "sag-prov-list mb-3" });
        for (const entry of matchedSkills) {
          const sk = entry.raw;
          skList.appendChild(
            el("div", { className: "sag-prov-row py-2" }, [
              el("div", { className: "sag-prov-row-info" }, [
                el("div", { className: "d-flex flex-wrap align-items-center gap-1" }, [
                  el("code", { className: "small text-light", text: sk.name }),
                  ...(sk.projectScoped ? [el("span", { className: "badge text-bg-info", text: "project" })] : []),
                  ...(sk.isBuiltin ? [el("span", { className: "badge text-bg-secondary", text: "built-in" })] : []),
                  ...(sk.disabled ? [el("span", { className: "badge text-bg-warning text-dark", text: "disabled" })] : []),
                ]),
                ...(sk.description
                  ? [el("div", { className: "small text-secondary", text: sk.description })]
                  : []),
                ...(sk.location
                  ? [
                      el("div", {
                        className: "small text-secondary font-monospace text-truncate",
                        text: sk.location,
                        title: sk.location,
                      }),
                    ]
                  : []),
                ...(sk.overriddenLocations && sk.overriddenLocations.length > 0
                  ? [
                      el("div", {
                        className: "small text-warning-emphasis font-monospace text-truncate",
                        text: `Overrides: ${sk.overriddenLocations.join(", ")}`,
                        title: `Overrides: ${sk.overriddenLocations.join(", ")}`,
                      }),
                    ]
                  : []),
              ]),
            ]),
          );
        }
        resultsBox.appendChild(skList);
      }

      const agentsCountLabel = hasQuery
        ? `${matchedAgents.length}/${data.agents.length}`
        : `${data.agents.length}`;
      resultsBox.appendChild(
        el("h4", {
          className: "h6 text-info mb-2",
          text: `Local Agents (${agentsCountLabel})`,
        }),
      );

      if (matchedAgents.length === 0) {
        resultsBox.appendChild(
          el("div", {
            className: "sag-prov-empty small text-secondary",
            text: hasQuery
              ? "No local agent definitions match your search."
              : "No local agent definitions discovered.",
          }),
        );
      } else {
        const agList = el("div", { className: "sag-prov-list" });
        for (const entry of matchedAgents) {
          const ag = entry.raw;
          agList.appendChild(
            el("div", { className: "sag-prov-row py-2" }, [
              el("div", { className: "sag-prov-row-info" }, [
                el("div", { className: "d-flex flex-wrap align-items-center gap-1" }, [
                  el("code", { className: "small text-light", text: ag.name }),
                  ...(ag.displayName && ag.displayName !== ag.name
                    ? [el("span", { className: "small fw-semibold", text: ag.displayName })]
                    : []),
                  ...(ag.kind ? [el("span", { className: "badge text-bg-secondary", text: ag.kind })] : []),
                ]),
                ...(ag.description
                  ? [el("div", { className: "small text-secondary", text: ag.description })]
                  : []),
                ...(ag.location
                  ? [
                      el("div", {
                        className: "small text-secondary font-monospace text-truncate",
                        text: ag.location,
                        title: ag.location,
                      }),
                    ]
                  : []),
              ]),
            ]),
          );
        }
        resultsBox.appendChild(agList);
      }
    };

    searchInput.addEventListener("input", renderFiltered);
    renderFiltered();
  };

  await load();
}

/**
 * Renders the unified MCP & Tools settings tab with MCP Servers, Tools
 * Inventory, and Skills & Agents sub-tabs.
 */
export async function renderMCPAndToolsTab(
  container: HTMLElement,
  sessionId: string,
  initialSubTab: MCPToolsSubTab,
  onSubTabChange?: (next: MCPToolsSubTab) => void,
  callbacks?: MCPToolsCallbacks,
): Promise<void> {
  let sub: MCPToolsSubTab = initialSubTab;
  let renderSeq = 0;

  const render = async (): Promise<void> => {
    const seq = ++renderSeq;
    clearNode(container);

    const subSpecs: readonly { id: MCPToolsSubTab; label: string }[] = [
      { id: "mcp", label: "MCP Servers" },
      { id: "tools", label: "Tools Inventory" },
      { id: "skills", label: "Skills & Agents" },
    ];

    const subBar = el(
      "div",
      {
        className: "sag-prov-scope-seg",
        attrs: { role: "tablist", "aria-label": "MCP and Tools sections" },
      },
      subSpecs.map((spec) =>
        btn(
          spec.label,
          "sag-prov-scope-btn",
          () => {
            if (sub === spec.id) return;
            sub = spec.id;
            onSubTabChange?.(sub);
            void render();
          },
          {
            role: "tab",
            "aria-selected": sub === spec.id ? "true" : "false",
            "aria-pressed": sub === spec.id ? "true" : "false",
          },
        ),
      ),
    );

    container.appendChild(
      el("div", { className: "sag-prov-header" }, [
        el("div", undefined, [
          el("h3", { className: "sag-prov-title", text: "MCP & Tools" }),
          el("p", {
            className: "sag-prov-subtitle",
            text: "Connect external MCP servers, manage tool permissions, and inspect skills.",
          }),
        ]),
        el("div", { className: "sag-prov-header-actions" }, [subBar]),
      ]),
    );

    const inner = el("div");
    container.appendChild(inner);

    if (sub === "mcp") {
      await renderMCPServersSubTab(inner, sessionId, callbacks);
    } else if (sub === "tools") {
      await renderToolsInventorySubTab(
        inner,
        sessionId,
        () => {
          sub = "mcp";
          onSubTabChange?.(sub);
          void render();
        },
        callbacks,
      );
    } else {
      await renderSkillsAndAgentsSubTab(inner, sessionId, callbacks);
    }

    if (seq !== renderSeq) return;
  };

  await render();
}
