// Crisp inline SVG category icons and safe highlight-span builders for the
// Desktop composer slash popup and inline command/skill chips.

import { el } from "./dom.ts";
import type { DescSnippet, SlashIconKind, TextRange } from "./slash_chips_model.ts";

const SVG_NS = "http://www.w3.org/2000/svg";

/**
 * Creates a crisp 14x14 monochrome stroke SVG icon for a slash command or
 * skill category. Avoids emoji and inline styles to stay CSP-clean.
 */
export function createSlashIconSvg(kind: SlashIconKind, className: string): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("width", "14");
  svg.setAttribute("height", "14");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "1.4");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", className);

  const addPath = (d: string): void => {
    const p = document.createElementNS(SVG_NS, "path");
    p.setAttribute("d", d);
    svg.appendChild(p);
  };
  const addRect = (x: string, y: string, w: string, h: string, rx: string): void => {
    const r = document.createElementNS(SVG_NS, "rect");
    r.setAttribute("x", x);
    r.setAttribute("y", y);
    r.setAttribute("width", w);
    r.setAttribute("height", h);
    r.setAttribute("rx", rx);
    svg.appendChild(r);
  };
  const addCircle = (cx: string, cy: string, r: string): void => {
    const c = document.createElementNS(SVG_NS, "circle");
    c.setAttribute("cx", cx);
    c.setAttribute("cy", cy);
    c.setAttribute("r", r);
    svg.appendChild(c);
  };

  switch (kind) {
    case "plan":
      // Checklist / structured plan box (Antigravity style).
      addRect("2.25", "2.5", "11.5", "11", "2");
      addPath("M5 6h.01M7.25 6h3.75M5 8.75h.01M7.25 8.75h3.75M5 11.25h.01M7.25 11.25h2.5");
      break;
    case "grill":
      // Speech bubble with dialogue lines.
      addPath("M3 3.25h10a1.25 1.25 0 0 1 1.25 1.25v6a1.25 1.25 0 0 1-1.25 1.25H6.5L3.5 14v-2.25H3A1.25 1.25 0 0 1 1.75 10.5v-6A1.25 1.25 0 0 1 3 3.25Z");
      addPath("M5.25 6.5h5.5M5.25 9h3.5");
      break;
    case "skill":
      // Rounded code-brackets badge `<>` (Antigravity style).
      addRect("2", "2.75", "12", "10.5", "2");
      addPath("M6.5 6.25 4.75 8 6.5 9.75M9.5 6.25 11.25 8 9.5 9.75");
      break;
    case "goal":
      // Target bullseye.
      addCircle("8", "8", "5.75");
      addCircle("8", "8", "2.75");
      addPath("M8 8h.01");
      break;
    case "btw":
      // Side-question speech bubble with question mark.
      addPath("M3 3h10a1.25 1.25 0 0 1 1.25 1.25v6A1.25 1.25 0 0 1 13 11.5H6.5L3.5 13.75V11.5H3a1.25 1.25 0 0 1-1.25-1.25v-6A1.25 1.25 0 0 1 3 3Z");
      addPath("M6.6 5.9a1.45 1.45 0 0 1 2.7.6c0 .9-1.3 1.15-1.3 1.9M8 10h.01");
      break;
    case "ask":
      // Question circle.
      addCircle("8", "8", "5.75");
      addPath("M6.4 6.3a1.7 1.7 0 0 1 3.2.7c0 1.1-1.6 1.4-1.6 2.3M8 11.4h.01");
      break;
    case "debug":
      // Bug outline.
      addRect("5.25", "5.25", "5.5", "6.75", "2.5");
      addPath("M6.25 5.25V4.2a1.75 1.75 0 0 1 3.5 0v1.05M3 7.25h2.25M10.75 7.25H13M2.75 10h2.5M10.75 10h2.5M4 4.5l1.5 1.25M12 4.5l-1.5 1.25");
      break;
    case "agent":
      // Lightning bolt.
      addPath("M9 1.75 3.75 9h4l-.75 5.25L12.25 7h-4L9 1.75Z");
      break;
    case "team":
      // Hub-and-spoke team coordination nodes.
      addCircle("8", "4", "1.75");
      addCircle("4", "11.5", "1.75");
      addCircle("12", "11.5", "1.75");
      addPath("M7.1 5.5 4.9 9.9M8.9 5.5l2.2 4.4M5.75 11.5h4.5");
      break;
    case "shell":
      // Terminal prompt `>_`.
      addRect("2", "2.75", "12", "10.5", "2");
      addPath("M5 6.5 7 8 5 9.5M8.25 9.75h2.75");
      break;
    case "chat":
      // Chat bubble.
      addPath("M3 3.5h10a1.25 1.25 0 0 1 1.25 1.25v5.5A1.25 1.25 0 0 1 13 11.5H6.5L3.5 13.75V11.5H3a1.25 1.25 0 0 1-1.25-1.25v-5.5A1.25 1.25 0 0 1 3 3.5Z");
      break;
    case "settings":
      // Sliders.
      addPath("M2.5 5h11M2.5 8h11M2.5 11h11");
      addCircle("6", "5", "1.1");
      addCircle("10.5", "8", "1.1");
      addCircle("5", "11", "1.1");
      break;
    case "tools":
      // Wrench / utility.
      addPath("M10.6 2.8a3 3 0 0 0-3.7 3.7L3.1 10.3a1.4 1.4 0 1 0 2 2l3.8-3.8a3 3 0 0 0 3.7-3.7l-1.7 1.7-1.9-1.9 1.6-1.8Z");
      break;
    case "memory":
      // Stacked layers.
      addPath("M8 2.5 2.5 5.5 8 8.5l5.5-3L8 2.5ZM2.5 8.25 8 11.25l5.5-3M2.5 10.75 8 13.75l5.5-3");
      break;
    case "info":
      // Info circle.
      addCircle("8", "8", "5.75");
      addPath("M8 7.25v3.5M8 5h.01");
      break;
    default:
      // Slash badge.
      addRect("2", "2.75", "12", "10.5", "2");
      addPath("M9.25 5.25 6.75 10.75");
      break;
  }

  return svg;
}

/**
 * Renders `text` into a container element, wrapping the inclusive-start
 * exclusive-end `range` in `<span class="sag-comp-match">`. Uses text nodes
 * only (never innerHTML).
 */
export function appendHighlightedText(
  parent: HTMLElement,
  text: string,
  range: TextRange | null,
): void {
  if (!range || range.start < 0 || range.end <= range.start || range.start >= text.length) {
    parent.appendChild(document.createTextNode(text));
    return;
  }
  const end = Math.min(text.length, range.end);
  if (range.start > 0) {
    parent.appendChild(document.createTextNode(text.slice(0, range.start)));
  }
  parent.appendChild(
    el("span", {
      className: "sag-comp-match",
      text: text.slice(range.start, end),
    }),
  );
  if (end < text.length) {
    parent.appendChild(document.createTextNode(text.slice(end)));
  }
}

/** Appends a centered description snippet with ellipsis markers and highlight. */
export function appendDescSnippet(parent: HTMLElement, snippet: DescSnippet): void {
  if (snippet.prefixEllipsis) {
    parent.appendChild(document.createTextNode("..."));
  }
  appendHighlightedText(parent, snippet.text, snippet.matchRange);
  if (snippet.suffixEllipsis) {
    parent.appendChild(document.createTextNode("..."));
  }
}
