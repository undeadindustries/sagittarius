import assert from "node:assert/strict";
import test from "node:test";
import { el, isIMEComposing } from "../src/dom.ts";

class FakeElement {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.attrs = new Map();
    this.children = [];
  }
  setAttribute(name, value) {
    this.attrs.set(name, String(value));
  }
  getAttribute(name) {
    return this.attrs.has(name) ? this.attrs.get(name) : null;
  }
  appendChild(child) {
    this.children.push(child);
    return child;
  }
}

function withFakeDocument(fn) {
  const prev = globalThis.document;
  globalThis.document = {
    createElement(tag) {
      return new FakeElement(tag);
    },
    createTextNode(text) {
      return { textContent: String(text) };
    },
  };
  try {
    return fn();
  } finally {
    if (prev === undefined) {
      delete globalThis.document;
    } else {
      globalThis.document = prev;
    }
  }
}

test("el disables autocapitalize, autocorrect, and spellcheck on text inputs by default", () => {
  withFakeDocument(() => {
    for (const attrs of [
      undefined,
      { type: "text" },
      { type: "search" },
      { type: "url" },
      { type: "password" },
      { type: "email" },
    ]) {
      const inp = el("input", attrs ? { attrs } : undefined);
      assert.equal(inp.getAttribute("autocapitalize"), "none");
      assert.equal(inp.getAttribute("autocorrect"), "off");
      assert.equal(inp.getAttribute("spellcheck"), "false");
    }
  });
});

test("el does not add text-substitution attributes to non-text inputs", () => {
  withFakeDocument(() => {
    for (const type of ["checkbox", "radio", "file", "hidden", "range", "button", "submit"]) {
      const inp = el("input", { attrs: { type } });
      assert.equal(inp.getAttribute("autocapitalize"), null);
      assert.equal(inp.getAttribute("autocorrect"), null);
      assert.equal(inp.getAttribute("spellcheck"), null);
    }
  });
});

test("el disables autocapitalize and autocorrect on textareas without forcing spellcheck", () => {
  withFakeDocument(() => {
    const area = el("textarea");
    assert.equal(area.getAttribute("autocapitalize"), "none");
    assert.equal(area.getAttribute("autocorrect"), "off");
    assert.equal(area.getAttribute("spellcheck"), null);
  });
});

test("el allows caller attrs to override literal-text defaults", () => {
  withFakeDocument(() => {
    const inp = el("input", {
      attrs: {
        type: "text",
        autocapitalize: "sentences",
        autocorrect: "on",
        spellcheck: "true",
      },
    });
    assert.equal(inp.getAttribute("autocapitalize"), "sentences");
    assert.equal(inp.getAttribute("autocorrect"), "on");
    assert.equal(inp.getAttribute("spellcheck"), "true");
  });
});

test("isIMEComposing detects standard isComposing and WKWebView legacy keyCode 229", () => {
  assert.equal(isIMEComposing({ isComposing: false, keyCode: 13 }), false);
  assert.equal(isIMEComposing({ isComposing: false, keyCode: 27 }), false);
  assert.equal(isIMEComposing({ isComposing: true, keyCode: 13 }), true);
  assert.equal(isIMEComposing({ isComposing: false, keyCode: 229 }), true);
  assert.equal(isIMEComposing({ isComposing: true, keyCode: 229 }), true);
});
