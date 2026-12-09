/**
 * Strict allowlist HTML sanitizer for language-server documentation.
 *
 * Hover text, completion docs, and signature help come from the language
 * server as Markdown that @codemirror/lsp-client renders with `marked` and
 * assigns via innerHTML. Server output is untrusted (a malicious repository
 * can steer what gopls or a TypeScript server says), so every rendered string
 * passes through here first via LSPClientConfig.sanitizeHTML.
 *
 * Design: parse into an inert tree, then re-serialize with our own escaping
 * instead of returning the parser's markup. Only allowlisted HTML-namespace
 * elements survive, attributes are rebuilt from scratch, and every text node
 * is escaped, so re-parsing the output cannot produce elements we did not
 * emit (this is what defeats mutation-XSS round trips). Dangerous containers
 * (script, style, svg, math, template, ...) are dropped with their content;
 * anything else unknown is unwrapped to its children.
 *
 * The core works on a minimal structural node interface so it can be unit
 * tested in Node without a DOM; the browser entry point uses DOMParser, which
 * produces an inert document (no script execution, no resource loads).
 */

const ELEMENT_NODE = 1;
const TEXT_NODE = 3;

/** Nesting beyond this is dropped; real docs never get close and it bounds recursion. */
const MAX_DEPTH = 48;

const ALLOWED_TAGS: ReadonlySet<string> = new Set([
  "p", "pre", "code", "span", "em", "strong", "b", "i", "a", "ul", "ol", "li",
  "h1", "h2", "h3", "h4", "h5", "h6", "hr", "br", "blockquote",
  "table", "thead", "tbody", "tr", "th", "td", "del",
]);

const VOID_TAGS: ReadonlySet<string> = new Set(["br", "hr"]);

/** Elements removed together with everything inside them. */
const DROP_WITH_CONTENT: ReadonlySet<string> = new Set([
  "script", "style", "template", "iframe", "frame", "frameset", "object", "embed",
  "applet", "noscript", "noembed", "noframes", "svg", "math", "textarea", "title",
  "head", "select", "option", "img", "picture", "video", "audio", "source", "track",
  "canvas", "form", "input", "button", "link", "meta", "base", "xmp", "plaintext",
  "portal", "dialog",
]);

/** Elements that may keep a filtered class attribute (syntax-highlight spans). */
const CLASS_TAGS: ReadonlySet<string> = new Set(["span", "code"]);

/**
 * Class tokens allowed through: CodeMirror's generated highlight classes
 * ("ͼ" + base36), classic "tok-*" names, and marked's "language-*" fence tag.
 * Anything else is dropped so docs cannot borrow app or Bootstrap classes
 * (e.g. "position-fixed") to overlay the UI.
 */
const SAFE_CLASS_TOKEN = /^(?:ͼ[0-9a-z]+|tok-[a-z0-9-]+|language-[A-Za-z0-9_+#.-]+)$/;

/** Minimal node shape shared by the browser DOM and the test parser. */
export interface SanitizeNode {
  readonly nodeType: number;
  readonly nodeName: string;
  readonly nodeValue: string | null;
  readonly childNodes: ArrayLike<SanitizeNode>;
  getAttribute?(name: string): string | null;
}

/** Escapes text content for HTML. */
export function escapeHtmlText(text: string): string {
  return text.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

/** Escapes a double-quoted attribute value. */
export function escapeHtmlAttr(value: string): string {
  return escapeHtmlText(value).replace(/"/g, "&quot;").replace(/'/g, "&#39;");
}

/** Returns the normalized href when it is an absolute https: URL, else null. */
export function safeLinkHref(raw: string | null | undefined): string | null {
  if (!raw) return null;
  try {
    const url = new URL(raw.trim());
    return url.protocol === "https:" ? url.href : null;
  } catch {
    return null;
  }
}

function filteredClass(raw: string | null | undefined): string {
  if (!raw) return "";
  return raw
    .split(/\s+/)
    .filter((tok) => tok !== "" && SAFE_CLASS_TOKEN.test(tok))
    .join(" ");
}

function serializeChildren(node: SanitizeNode, depth: number): string {
  let out = "";
  const kids = node.childNodes;
  for (let i = 0; i < kids.length; i++) {
    const child = kids[i];
    if (child) out += serializeNode(child, depth + 1);
  }
  return out;
}

function serializeNode(node: SanitizeNode, depth: number): string {
  if (depth > MAX_DEPTH) return "";
  if (node.nodeType === TEXT_NODE) return escapeHtmlText(node.nodeValue ?? "");
  // Comments, CDATA, processing instructions, doctypes: never emitted.
  if (node.nodeType !== ELEMENT_NODE) return "";

  const tag = node.nodeName.toLowerCase();
  if (DROP_WITH_CONTENT.has(tag)) return "";
  if (!ALLOWED_TAGS.has(tag)) return serializeChildren(node, depth);

  let attrs = "";
  if (CLASS_TAGS.has(tag)) {
    const cls = filteredClass(node.getAttribute?.("class"));
    if (cls) attrs += ` class="${escapeHtmlAttr(cls)}"`;
  } else if (tag === "a") {
    const href = safeLinkHref(node.getAttribute?.("href"));
    // A link without a safe target is just text.
    if (!href) return serializeChildren(node, depth);
    attrs += ` href="${escapeHtmlAttr(href)}" target="_blank" rel="noopener noreferrer"`;
  }

  if (VOID_TAGS.has(tag)) return `<${tag}${attrs}>`;
  return `<${tag}${attrs}>${serializeChildren(node, depth)}</${tag}>`;
}

/** Serializes the children of an already-parsed container through the allowlist. */
export function sanitizeTree(container: SanitizeNode): string {
  return serializeChildren(container, 0);
}

/**
 * Browser entry point passed to LSPClientConfig.sanitizeHTML. Falls back to
 * fully escaped text if parsing is unavailable, never to the raw input.
 */
export function sanitizeLspHtml(html: string): string {
  if (typeof DOMParser === "undefined") return escapeHtmlText(html);
  try {
    const doc = new DOMParser().parseFromString(html, "text/html");
    return sanitizeTree(doc.body);
  } catch {
    return escapeHtmlText(html);
  }
}
