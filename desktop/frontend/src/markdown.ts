import { btn, clearNode, el } from "./dom.ts";

export type MarkdownBlock =
  | { kind: "code"; lang: string; code: string }
  | { kind: "heading"; level: 1 | 2 | 3 | 4 | 5 | 6; text: string }
  | { kind: "hr" }
  | { kind: "blockquote"; lines: string[] }
  | { kind: "list"; ordered: boolean; items: string[] }
  | { kind: "table"; headers: string[]; rows: string[][] }
  | { kind: "paragraph"; text: string };

export type InlineToken =
  | { kind: "text"; text: string }
  | { kind: "code"; text: string }
  | { kind: "strong"; text: string }
  | { kind: "em"; text: string }
  | { kind: "link"; label: string; href: string };

// sanitizeHref allows only http: and https: URLs. Any javascript:, data:,
// vbscript:, file:, or malformed URL returns null so it renders as plain text.
export function sanitizeHref(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === "http:" || parsed.protocol === "https:") {
      return parsed.toString();
    }
    return null;
  } catch {
    return null;
  }
}

export function parseInlineTokens(text: string): InlineToken[] {
  const tokens: InlineToken[] = [];
  const pattern =
    /`([^`\n]+)`|\*\*([^*\n]+)\*\*|\*([^*\n]+)\*|\[([^\]\n]+)\]\(([^)\s]+)\)/g;
  let lastIndex = 0;
  let match: RegExpExecArray | null = pattern.exec(text);

  while (match !== null) {
    if (match.index > lastIndex) {
      tokens.push({ kind: "text", text: text.slice(lastIndex, match.index) });
    }
    const [full, inlineCode, boldText, emText, linkLabel, linkHref] = match;
    if (inlineCode !== undefined) {
      tokens.push({ kind: "code", text: inlineCode });
    } else if (boldText !== undefined) {
      tokens.push({ kind: "strong", text: boldText });
    } else if (emText !== undefined) {
      tokens.push({ kind: "em", text: emText });
    } else if (linkLabel !== undefined && linkHref !== undefined) {
      const safe = sanitizeHref(linkHref);
      if (safe !== null) {
        tokens.push({ kind: "link", label: linkLabel, href: safe });
      } else {
        tokens.push({ kind: "text", text: full });
      }
    }
    lastIndex = match.index + full.length;
    match = pattern.exec(text);
  }

  if (lastIndex < text.length) {
    tokens.push({ kind: "text", text: text.slice(lastIndex) });
  }
  return tokens;
}

export function parseMarkdownBlocks(markdown: string): MarkdownBlock[] {
  const lines = markdown.replace(/\r\n/g, "\n").split("\n");
  const blocks: MarkdownBlock[] = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i] ?? "";

    // CommonMark fenced code block (``` or ~~~, 3+ fence chars).
    const fenceMatch = /^(\s*)(`{3,}|~{3,})(.*)$/.exec(line);
    if (fenceMatch) {
      const fenceChars = fenceMatch[2] ?? "```";
      const fenceChar = fenceChars[0] ?? "`";
      const fenceLen = fenceChars.length;
      const lang = (fenceMatch[3] ?? "").trim().split(/\s+/)[0] ?? "";
      const codeLines: string[] = [];
      i++;
      while (i < lines.length) {
        const cur = lines[i] ?? "";
        const closeRe = new RegExp(`^\\s*${fenceChar}{${fenceLen},}\\s*$`);
        if (closeRe.test(cur)) {
          i++;
          break;
        }
        codeLines.push(cur);
        i++;
      }
      blocks.push({ kind: "code", lang, code: codeLines.join("\n") });
      continue;
    }

    if (line.trim() === "") {
      i++;
      continue;
    }

    if (/^\s*(?:---|\*\*\*|___)\s*$/.test(line)) {
      blocks.push({ kind: "hr" });
      i++;
      continue;
    }

    const headingMatch = /^(#{1,6})\s+(.+?)\s*$/.exec(line);
    if (headingMatch) {
      const hashes = headingMatch[1] ?? "#";
      const headingText = headingMatch[2] ?? "";
      const level = Math.min(6, Math.max(1, hashes.length)) as 1 | 2 | 3 | 4 | 5 | 6;
      blocks.push({ kind: "heading", level, text: headingText });
      i++;
      continue;
    }

    if (/^\s*>\s?/.test(line)) {
      const quoteLines: string[] = [];
      while (i < lines.length && /^\s*>\s?/.test(lines[i] ?? "")) {
        quoteLines.push((lines[i] ?? "").replace(/^\s*>\s?/, ""));
        i++;
      }
      blocks.push({ kind: "blockquote", lines: quoteLines });
      continue;
    }

    // Pipe table: header row + separator row.
    const nextLine = lines[i + 1] ?? "";
    if (
      line.includes("|") &&
      /^\s*\|?(?:\s*:?-{3,}:?\s*\|)+\s*:?-{3,}:?\s*\|?\s*$/.test(nextLine)
    ) {
      const splitRow = (raw: string): string[] => {
        const trimmed = raw.trim().replace(/^\|/, "").replace(/\|$/, "");
        return trimmed.split("|").map((c) => c.trim());
      };
      const headers = splitRow(line);
      const rows: string[][] = [];
      i += 2;
      while (i < lines.length) {
        const rowLine = lines[i] ?? "";
        if (!rowLine.trim() || !rowLine.includes("|")) break;
        rows.push(splitRow(rowLine));
        i++;
      }
      blocks.push({ kind: "table", headers, rows });
      continue;
    }

    const ulMatch = /^\s*[-*+]\s+(.+)$/.exec(line);
    if (ulMatch) {
      const items: string[] = [];
      while (i < lines.length) {
        const m = /^\s*[-*+]\s+(.+)$/.exec(lines[i] ?? "");
        if (!m) break;
        items.push(m[1] ?? "");
        i++;
      }
      blocks.push({ kind: "list", ordered: false, items });
      continue;
    }

    const olMatch = /^\s*\d+\.\s+(.+)$/.exec(line);
    if (olMatch) {
      const items: string[] = [];
      while (i < lines.length) {
        const m = /^\s*\d+\.\s+(.+)$/.exec(lines[i] ?? "");
        if (!m) break;
        items.push(m[1] ?? "");
        i++;
      }
      blocks.push({ kind: "list", ordered: true, items });
      continue;
    }

    const paraLines: string[] = [line];
    i++;
    while (i < lines.length) {
      const cur = lines[i] ?? "";
      if (
        cur.trim() === "" ||
        /^(\s*)(`{3,}|~{3,})/.test(cur) ||
        /^(#{1,6})\s+/.test(cur) ||
        /^\s*>\s?/.test(cur) ||
        /^\s*[-*+]\s+/.test(cur) ||
        /^\s*\d+\.\s+/.test(cur)
      ) {
        break;
      }
      paraLines.push(cur);
      i++;
    }
    blocks.push({ kind: "paragraph", text: paraLines.join("\n") });
  }

  return blocks;
}

function renderInlineInto(parent: HTMLElement, text: string): void {
  const lines = text.split("\n");
  lines.forEach((line, idx) => {
    if (idx > 0) {
      parent.appendChild(document.createElement("br"));
    }
    for (const tok of parseInlineTokens(line)) {
      switch (tok.kind) {
        case "text":
          parent.appendChild(document.createTextNode(tok.text));
          break;
        case "code":
          parent.appendChild(el("code", { className: "sag-inline-code", text: tok.text }));
          break;
        case "strong":
          parent.appendChild(el("strong", { text: tok.text }));
          break;
        case "em":
          parent.appendChild(el("em", { text: tok.text }));
          break;
        case "link": {
          const a = el("a", {
            className: "link-info",
            text: tok.label,
            attrs: {
              href: tok.href,
              target: "_blank",
              rel: "noopener noreferrer",
            },
          });
          parent.appendChild(a);
          break;
        }
      }
    }
  });
}

export function renderMarkdownInto(
  container: HTMLElement,
  markdown: string,
  onCopy: (code: string) => void,
): void {
  clearNode(container);
  const blocks = parseMarkdownBlocks(markdown);
  for (const block of blocks) {
    switch (block.kind) {
      case "code": {
        const copyButton = btn(
          "Copy",
          "btn btn-sm btn-outline-secondary py-0 px-2",
          () => {
            onCopy(block.code);
            copyButton.textContent = "Copied";
            window.setTimeout(() => {
              copyButton.textContent = "Copy";
            }, 1400);
          },
          { "aria-label": "Copy code block" },
        );
        const header = el(
          "div",
          {
            className:
              "sag-code-header d-flex align-items-center justify-content-between px-3 py-1",
          },
          [
            el("span", {
              className: "text-secondary small font-monospace",
              text: block.lang || "code",
            }),
            copyButton,
          ],
        );
        const pre = el("pre", { className: "sag-code-pre mb-0 p-3" }, [
          el("code", { text: block.code }),
        ]);
        container.appendChild(el("div", { className: "sag-code-block my-2" }, [header, pre]));
        break;
      }
      case "heading": {
        // Clamp transcript headings to h3..h6 so page h1 and section h2 outline stays valid.
        const tagLevel = Math.min(6, block.level + 2);
        const tag = `h${tagLevel}` as "h3" | "h4" | "h5" | "h6";
        const h = el(tag, { className: "mt-3 mb-2 fw-semibold" });
        renderInlineInto(h, block.text);
        container.appendChild(h);
        break;
      }
      case "hr":
        container.appendChild(el("hr", { className: "my-3 border-secondary" }));
        break;
      case "blockquote": {
        const bq = el("blockquote", {
          className: "sag-blockquote ps-3 my-2 text-body-secondary",
        });
        renderInlineInto(bq, block.lines.join("\n"));
        container.appendChild(bq);
        break;
      }
      case "list": {
        const listEl = el(block.ordered ? "ol" : "ul", { className: "my-2 ps-4" });
        for (const itemText of block.items) {
          const li = el("li", { className: "mb-1" });
          renderInlineInto(li, itemText);
          listEl.appendChild(li);
        }
        container.appendChild(listEl);
        break;
      }
      case "table": {
        const theadRow = el("tr");
        for (const hText of block.headers) {
          const th = el("th", { attrs: { scope: "col" } });
          renderInlineInto(th, hText);
          theadRow.appendChild(th);
        }
        const tbody = el("tbody");
        for (const row of block.rows) {
          const tr = el("tr");
          for (const cell of row) {
            const td = el("td");
            renderInlineInto(td, cell);
            tr.appendChild(td);
          }
          tbody.appendChild(tr);
        }
        const table = el(
          "table",
          { className: "table table-sm table-bordered my-2 align-middle" },
          [el("thead", undefined, [theadRow]), tbody],
        );
        container.appendChild(el("div", { className: "table-responsive" }, [table]));
        break;
      }
      case "paragraph": {
        const p = el("p", { className: "mb-2" });
        renderInlineInto(p, block.text);
        container.appendChild(p);
        break;
      }
    }
  }
}

export interface DiffLine {
  kind: "meta" | "hunk" | "add" | "del" | "ctx";
  text: string;
}

export function parseUnifiedDiff(diffText: string): DiffLine[] {
  return diffText
    .replace(/\r\n/g, "\n")
    .split("\n")
    .map((line): DiffLine => {
      if (line.startsWith("+++") || line.startsWith("---") || line.startsWith("diff ")) {
        return { kind: "meta", text: line };
      }
      if (line.startsWith("@@")) {
        return { kind: "hunk", text: line };
      }
      if (line.startsWith("+")) {
        return { kind: "add", text: line };
      }
      if (line.startsWith("-")) {
        return { kind: "del", text: line };
      }
      return { kind: "ctx", text: line };
    });
}

export function renderUnifiedDiff(diffText: string): HTMLElement {
  const wrapper = el("div", {
    className: "sag-diff-view font-monospace small my-2",
    attrs: { role: "region", "aria-label": "Unified file diff" },
  });
  for (const line of parseUnifiedDiff(diffText)) {
    wrapper.appendChild(
      el("div", {
        className: `sag-diff-line sag-diff-${line.kind}`,
        text: line.text || " ",
      }),
    );
  }
  return wrapper;
}
