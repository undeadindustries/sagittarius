import { btn, el } from "./dom.ts";
import type { ContentBlock } from "./types.ts";

export const MAX_INLINE_TEXT_BYTES = 512 * 1024;
export const MAX_ATTACHMENT_BYTES = 5 * 1024 * 1024;

export type AttachmentKind = "image" | "pdf" | "text" | "binary";

export type ClassifyAttachmentResult =
  | { ok: true; kind: AttachmentKind; block: ContentBlock }
  | { ok: false; error: string };

export interface AttachmentChipInfo {
  badge: "IMG" | "PDF" | "HTML" | "TXT" | "FILE";
  label: string;
  isImage: boolean;
}

const INLINE_IMAGE_MIMES: ReadonlySet<string> = new Set([
  "image/png",
  "image/jpeg",
  "image/webp",
  "image/gif",
]);

function normalizeMime(raw: string): string {
  const semi = raw.indexOf(";");
  const trimmed = (semi >= 0 ? raw.slice(0, semi) : raw).trim().toLowerCase();
  if (trimmed === "image/jpg") return "image/jpeg";
  return trimmed;
}

export function sanitizeAttachmentBaseName(raw: string, fallback = "attachment"): string {
  const trimmed = raw.trim();
  if (!trimmed) return fallback;
  const slashIdx = Math.max(trimmed.lastIndexOf("/"), trimmed.lastIndexOf("\\"));
  const base = (slashIdx >= 0 ? trimmed.slice(slashIdx + 1) : trimmed).trim();
  return base || fallback;
}

function fileExtension(name: string): string {
  const dot = name.lastIndexOf(".");
  if (dot < 0 || dot === name.length - 1) return "";
  return name.slice(dot).toLowerCase();
}

function sniffInlineImageMime(name: string, normMime: string, bytes: Uint8Array): string {
  if (INLINE_IMAGE_MIMES.has(normMime)) return normMime;
  const ext = fileExtension(name);
  if (ext === ".png") return "image/png";
  if (ext === ".jpg" || ext === ".jpeg") return "image/jpeg";
  if (ext === ".webp") return "image/webp";
  if (ext === ".gif") return "image/gif";
  if (
    bytes.length >= 8 &&
    bytes[0] === 0x89 &&
    bytes[1] === 0x50 &&
    bytes[2] === 0x4e &&
    bytes[3] === 0x47
  ) {
    return "image/png";
  }
  if (bytes.length >= 3 && bytes[0] === 0xff && bytes[1] === 0xd8 && bytes[2] === 0xff) {
    return "image/jpeg";
  }
  if (
    bytes.length >= 12 &&
    bytes[0] === 0x52 &&
    bytes[1] === 0x49 &&
    bytes[2] === 0x46 &&
    bytes[3] === 0x46 &&
    bytes[8] === 0x57 &&
    bytes[9] === 0x45 &&
    bytes[10] === 0x42 &&
    bytes[11] === 0x50
  ) {
    return "image/webp";
  }
  if (
    bytes.length >= 6 &&
    bytes[0] === 0x47 &&
    bytes[1] === 0x49 &&
    bytes[2] === 0x46 &&
    bytes[3] === 0x38
  ) {
    return "image/gif";
  }
  return "";
}

function isPdfPayload(name: string, normMime: string, bytes: Uint8Array): boolean {
  if (normMime === "application/pdf" || fileExtension(name) === ".pdf") {
    return true;
  }
  return (
    bytes.length >= 5 &&
    bytes[0] === 0x25 &&
    bytes[1] === 0x50 &&
    bytes[2] === 0x44 &&
    bytes[3] === 0x46 &&
    bytes[4] === 0x2d
  );
}

function hasNullByte(bytes: Uint8Array): boolean {
  for (let i = 0; i < bytes.length; i++) {
    if (bytes[i] === 0) return true;
  }
  return false;
}

function decodeStrictUtf8(bytes: Uint8Array): string | null {
  if (hasNullByte(bytes)) return null;
  try {
    const dec = new TextDecoder("utf-8", { fatal: true });
    return dec.decode(bytes);
  } catch {
    return null;
  }
}

function inferTextMime(name: string, normMime: string): string {
  const ext = fileExtension(name);
  switch (ext) {
    case ".html":
    case ".htm":
      return "text/html";
    case ".md":
    case ".markdown":
      return "text/markdown";
    case ".json":
      return "application/json";
    case ".csv":
      return "text/csv";
    case ".xml":
      return "application/xml";
    case ".yaml":
    case ".yml":
      return "application/yaml";
    case ".svg":
      return "image/svg+xml";
  }
  if (normMime && normMime !== "application/octet-stream") {
    return normMime;
  }
  return "text/plain";
}

function escapeXmlAttr(raw: string): string {
  return raw
    .replace(/&/g, "&amp;")
    .replace(/"/g, "&quot;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/[\r\n]/g, " ");
}

export function formatAttachedTextBlock(name: string, mime: string, body: string): string {
  const safeBody = body.replace(/<\/attached_file>/g, "&lt;/attached_file&gt;");
  return `<attached_file name="${escapeXmlAttr(name)}" mime="${escapeXmlAttr(mime)}">\n${safeBody}\n</attached_file>`;
}

export function uint8ToBase64(bytes: Uint8Array): string {
  let binary = "";
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) {
    const slice = bytes.subarray(i, i + chunk);
    binary += String.fromCharCode(...slice);
  }
  return btoa(binary);
}

/**
 * Classifies raw file bytes into a Protocol v2 ContentBlock matching the Go
 * bridge's ReadAttachmentBlocks rules:
 * - Supported images (png/jpeg/webp/gif, <= 5 MiB) -> ContentImage
 * - PDFs (<= 5 MiB) -> ContentResource with base64 Data + application/pdf
 * - UTF-8 text without NUL bytes (<= 512 KiB) -> ContentResource inline <attached_file>
 * - Other binary or larger files (<= 5 MiB) -> ContentResource with base64 Data
 */
export function classifyAttachmentBytes(
  name: string,
  rawMime: string,
  bytes: Uint8Array,
): ClassifyAttachmentResult {
  const safeName = sanitizeAttachmentBaseName(name);
  if (bytes.byteLength === 0) {
    return { ok: false, error: `${safeName} is empty.` };
  }
  if (bytes.byteLength > MAX_ATTACHMENT_BYTES) {
    return { ok: false, error: `${safeName} exceeds the 5 MiB attachment limit.` };
  }
  const normMime = normalizeMime(rawMime);

  const imgMime = sniffInlineImageMime(safeName, normMime, bytes);
  if (imgMime) {
    return {
      ok: true,
      kind: "image",
      block: {
        type: "image",
        mimeType: imgMime,
        data: uint8ToBase64(bytes),
        text: safeName,
      },
    };
  }

  if (isPdfPayload(safeName, normMime, bytes)) {
    return {
      ok: true,
      kind: "pdf",
      block: {
        type: "resource",
        mimeType: "application/pdf",
        data: uint8ToBase64(bytes),
        uri: safeName,
        text: safeName,
      },
    };
  }

  if (bytes.byteLength <= MAX_INLINE_TEXT_BYTES) {
    const decoded = decodeStrictUtf8(bytes);
    if (decoded !== null) {
      const textMime = inferTextMime(safeName, normMime);
      return {
        ok: true,
        kind: "text",
        block: {
          type: "resource",
          mimeType: textMime,
          uri: safeName,
          text: formatAttachedTextBlock(safeName, textMime, decoded),
        },
      };
    }
  }

  return {
    ok: true,
    kind: "binary",
    block: {
      type: "resource",
      mimeType: normMime || "application/octet-stream",
      data: uint8ToBase64(bytes),
      uri: safeName,
      text: safeName,
    },
  };
}

export function attachmentChipInfo(block: ContentBlock, index: number): AttachmentChipInfo {
  if (block.type === "image") {
    return {
      badge: "IMG",
      label: sanitizeAttachmentBaseName(block.text ?? "", `image-${index + 1}`),
      isImage: true,
    };
  }
  const mime = normalizeMime(block.mimeType ?? "");
  let label = sanitizeAttachmentBaseName(block.uri ?? "", "");
  if (!label) {
    const txt = block.text ?? "";
    const match = /^<attached_file\s+name="([^"]+)"/.exec(txt);
    if (match && match[1]) {
      label = match[1];
    } else if (!txt.startsWith("<attached_file")) {
      label = sanitizeAttachmentBaseName(txt, "");
    }
  }
  if (!label) {
    label = `attachment-${index + 1}`;
  }
  if (mime === "application/pdf") {
    return { badge: "PDF", label, isImage: false };
  }
  if (mime === "text/html") {
    return { badge: "HTML", label, isImage: false };
  }
  if (!block.data) {
    return { badge: "TXT", label, isImage: false };
  }
  return { badge: "FILE", label, isImage: false };
}

export function extractClipboardFiles(dt: DataTransfer | null | undefined): File[] {
  if (!dt) return [];
  const fromItems: File[] = [];
  if (dt.items && dt.items.length > 0) {
    for (let i = 0; i < dt.items.length; i++) {
      const item = dt.items[i];
      if (item && item.kind === "file") {
        const f = item.getAsFile();
        if (f) fromItems.push(f);
      }
    }
  }
  if (fromItems.length > 0) {
    return fromItems;
  }
  return dt.files ? Array.from(dt.files) : [];
}

async function convertClipboardImageToPng(file: File): Promise<Uint8Array | null> {
  if (typeof document === "undefined" || typeof URL === "undefined") return null;
  const url = URL.createObjectURL(file);
  try {
    const img = await new Promise<HTMLImageElement>((resolve, reject) => {
      const imageEl = new Image();
      imageEl.onload = () => resolve(imageEl);
      imageEl.onerror = () => reject(new Error("decode image failed"));
      imageEl.src = url;
    });
    const width = img.naturalWidth || img.width;
    const height = img.naturalHeight || img.height;
    if (width <= 0 || height <= 0) return null;
    const canvas = document.createElement("canvas");
    canvas.width = width;
    canvas.height = height;
    const ctx = canvas.getContext("2d");
    if (!ctx) return null;
    ctx.drawImage(img, 0, 0);
    const blob = await new Promise<Blob | null>((resolve) => {
      canvas.toBlob((b) => resolve(b), "image/png");
    });
    if (!blob) return null;
    return new Uint8Array(await blob.arrayBuffer());
  } catch {
    return null;
  } finally {
    URL.revokeObjectURL(url);
  }
}

export async function browserFileToContentBlock(file: File): Promise<ClassifyAttachmentResult> {
  const normMime = normalizeMime(file.type);
  const rawName = file.name?.trim() || (normMime.startsWith("image/") ? "pasted-image.png" : "pasted-file");

  // Convert non-standard raster clipboard images (e.g. BMP/TIFF) to PNG automatically.
  if (
    normMime.startsWith("image/") &&
    !INLINE_IMAGE_MIMES.has(normMime) &&
    normMime !== "image/svg+xml"
  ) {
    const pngBytes = await convertClipboardImageToPng(file);
    if (pngBytes) {
      const stem = rawName.replace(/\.[^.]+$/, "") || "pasted-image";
      return classifyAttachmentBytes(`${stem}.png`, "image/png", pngBytes);
    }
  }

  const bytes = new Uint8Array(await file.arrayBuffer());
  return classifyAttachmentBytes(rawName, file.type, bytes);
}

function createUploadCloudIcon(): SVGSVGElement {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("width", "40");
  svg.setAttribute("height", "40");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "1.75");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("aria-hidden", "true");
  svg.classList.add("sag-attach-upload-icon");

  const cloud = document.createElementNS(ns, "path");
  cloud.setAttribute("d", "M7 18a4.6 4.4 0 0 1 0 -9a5 4.5 0 0 1 11 2h1a3.5 3.5 0 0 1 0 7h-1");
  const arrow = document.createElementNS(ns, "polyline");
  arrow.setAttribute("points", "9 15 12 12 15 15");
  const stem = document.createElementNS(ns, "line");
  stem.setAttribute("x1", "12");
  stem.setAttribute("y1", "12");
  stem.setAttribute("x2", "12");
  stem.setAttribute("y2", "21");

  svg.append(cloud, arrow, stem);
  return svg;
}

export interface AttachModalOutcome {
  attached: boolean;
  error?: string | undefined;
}

export type AttachActionResult = boolean | AttachModalOutcome;

export interface AttachModalOptions {
  onBrowse: () => Promise<AttachActionResult>;
  onBrowserFiles: (files: File[]) => Promise<AttachActionResult>;
}

export interface AttachModalHandle {
  close: () => void;
  isOpen: () => boolean;
  showError: (message: string) => void;
  clearError: () => void;
}

/**
 * Reports whether Wails v3 native file-drop handling is active for this window.
 * When true, elements carrying `[data-file-drop-target]` and
 * `data-attach-drop="true"` receive OS file drops through Go's
 * `WindowFilesDropped` -> `HandlePromptAttachmentsDropped` pipeline on macOS,
 * Linux, and Windows, so DOM `drop` handlers must skip `attachBrowserFiles`
 * (and let the event bubble to `documentElement` for Windows WebView2).
 */
export function isWailsNativeFileDropEnabled(
  win: unknown = typeof window !== "undefined" ? window : undefined,
): boolean {
  if (!win || typeof win !== "object") return false;
  const wails = (win as { _wails?: unknown })._wails;
  if (!wails || typeof wails !== "object") return false;
  const flags = (wails as { flags?: unknown }).flags;
  if (
    flags &&
    typeof flags === "object" &&
    (flags as { enableFileDrop?: unknown }).enableFileDrop === false
  ) {
    return false;
  }
  return true;
}

export function openAttachModal(opts: AttachModalOptions): AttachModalHandle {
  const dlg = el("dialog", {
    className: "sag-dialog-attach shadow-lg",
    attrs: { "aria-label": "Attach files" },
  });

  const closeModal = (): void => {
    if (dlg.open) {
      dlg.close();
    }
  };

  const closeBtn = btn("Close (Esc)", "btn btn-sm btn-outline-secondary", () => {
    closeModal();
  });

  const header = el(
    "div",
    { className: "sag-attach-modal-header" },
    [
      el("div", {}, [
        el("h2", { className: "h6 mb-0 fw-semibold", text: "Attach files" }),
        el("div", {
          className: "text-secondary small",
          text: "Upload images, PDFs, HTML, code, text, or binary files",
        }),
      ]),
      closeBtn,
    ],
  );

  const errorBanner = el("div", {
    className: "alert alert-danger py-2 px-3 small mb-2",
    attrs: { role: "alert" },
  });
  errorBanner.hidden = true;

  const showError = (message: string): void => {
    const trimmed = message.trim();
    errorBanner.textContent = trimmed;
    errorBanner.hidden = trimmed === "";
  };

  const clearError = (): void => {
    errorBanner.textContent = "";
    errorBanner.hidden = true;
  };

  const handleActionOutcome = (outcome: AttachActionResult): void => {
    if (typeof outcome === "boolean") {
      if (outcome) {
        closeModal();
      }
      return;
    }
    if (outcome.error) {
      showError(outcome.error);
      return;
    }
    clearError();
    if (outcome.attached) {
      closeModal();
    }
  };

  const browseBtn = btn(
    "Browse",
    "btn btn-primary px-4",
    () => {
      browseBtn.disabled = true;
      clearError();
      void opts
        .onBrowse()
        .then(handleActionOutcome, (err: unknown) => {
          showError(err instanceof Error ? err.message : String(err));
        })
        .finally(() => {
          browseBtn.disabled = false;
        });
    },
    { "aria-label": "Browse files from your computer" },
  );

  const dropzone = el(
    "div",
    {
      className: "sag-attach-dropzone",
      attrs: {
        "data-file-drop-target": "",
        "data-attach-drop": "true",
      },
    },
    [
      createUploadCloudIcon(),
      el("div", {
        className: "fw-semibold mt-2",
        text: "Drag files here",
      }),
      el("div", {
        className: "text-secondary small mb-3",
        text: "or choose files from Finder / Explorer",
      }),
      browseBtn,
      el("div", {
        className: "sag-attach-hint small text-secondary mt-3",
        text: "Tip: Press Cmd+V / Ctrl+V here or directly in the chat input to paste copied images and files.",
      }),
    ],
  );

  let dragDepth = 0;
  dropzone.addEventListener("dragenter", (ev) => {
    ev.preventDefault();
    dragDepth++;
    dropzone.classList.add("is-dragover");
  });
  dropzone.addEventListener("dragover", (ev) => {
    ev.preventDefault();
    if (ev.dataTransfer) {
      ev.dataTransfer.dropEffect = "copy";
    }
    dropzone.classList.add("is-dragover");
  });
  dropzone.addEventListener("dragleave", () => {
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) {
      dropzone.classList.remove("is-dragover");
    }
  });
  dropzone.addEventListener("drop", (ev) => {
    ev.preventDefault();
    dragDepth = 0;
    dropzone.classList.remove("is-dragover");
    if (isWailsNativeFileDropEnabled()) {
      return;
    }
    ev.stopPropagation();
    const dropped = ev.dataTransfer?.files ? Array.from(ev.dataTransfer.files) : [];
    if (dropped.length > 0) {
      clearError();
      void opts.onBrowserFiles(dropped).then(handleActionOutcome, (err: unknown) => {
        showError(err instanceof Error ? err.message : String(err));
      });
    }
  });

  dlg.addEventListener("paste", (ev) => {
    const pasted = extractClipboardFiles(ev.clipboardData);
    if (pasted.length === 0) return;
    ev.preventDefault();
    clearError();
    void opts.onBrowserFiles(pasted).then(handleActionOutcome, (err: unknown) => {
      showError(err instanceof Error ? err.message : String(err));
    });
  });

  dlg.addEventListener("click", (ev) => {
    if (ev.target !== dlg) return;
    const rect = dlg.getBoundingClientRect();
    const inside =
      ev.clientX >= rect.left &&
      ev.clientX <= rect.right &&
      ev.clientY >= rect.top &&
      ev.clientY <= rect.bottom;
    if (!inside) {
      closeModal();
    }
  });

  dlg.addEventListener("close", () => {
    dlg.remove();
  });

  dlg.append(header, errorBanner, dropzone);
  document.body.appendChild(dlg);
  dlg.showModal();
  browseBtn.focus();

  return {
    close: closeModal,
    isOpen: () => dlg.open,
    showError,
    clearError,
  };
}
