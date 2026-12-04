import assert from "node:assert/strict";
import test from "node:test";
import { TranscriptReconciler } from "../src/transcript.ts";

// Minimal stand-ins for the DOM surface the reconciler uses: a container with
// ordered children and nodes that can detach or swap themselves in place.
class FakeNode {
  constructor(label) {
    this.label = label;
    this.parent = null;
  }
  remove() {
    if (!this.parent) return;
    this.parent.children = this.parent.children.filter((c) => c !== this);
    this.parent = null;
  }
  replaceWith(node) {
    const parent = this.parent;
    assert.ok(parent, `replaceWith on detached node ${this.label}`);
    const idx = parent.children.indexOf(this);
    parent.children[idx] = node;
    node.parent = parent;
    this.parent = null;
  }
  before(node) {
    const parent = this.parent;
    assert.ok(parent, `before on detached node ${this.label}`);
    const idx = parent.children.indexOf(this);
    parent.children.splice(idx, 0, node);
    node.parent = parent;
  }
  after(node) {
    const parent = this.parent;
    assert.ok(parent, `after on detached node ${this.label}`);
    const idx = parent.children.indexOf(this);
    parent.children.splice(idx + 1, 0, node);
    node.parent = parent;
  }
}

class FakeContainer {
  constructor() {
    this.children = [];
  }
  appendChild(node) {
    node.parent = this;
    this.children.push(node);
    return node;
  }
  prepend(node) {
    node.parent = this;
    this.children.unshift(node);
  }
  clear() {
    for (const c of this.children) c.parent = null;
    this.children = [];
  }
  labels() {
    return this.children.map((c) => c.label);
  }
}

function setup() {
  const container = new FakeContainer();
  let builds = 0;
  const rec = new TranscriptReconciler(container, () => container.clear());
  const entry = (id, signature, extra = {}) => ({
    id,
    signature,
    build: () => {
      builds++;
      return new FakeNode(`${id}@${signature}`);
    },
    ...extra,
  });
  return { container, rec, entry, builds: () => builds };
}

test("reset then reconcile rebuilds without duplicating rows (resync regression)", () => {
  const { container, rec, entry } = setup();
  const rows = [entry("u1", "a"), entry("a1", "b")];
  rec.reconcile("s1", rows);
  assert.deepEqual(container.labels(), ["u1@a", "a1@b"]);

  // A resync or daemon reconnect resets the view and re-renders the same items.
  rec.reset();
  rec.reconcile("s1", rows);
  assert.deepEqual(container.labels(), ["u1@a", "a1@b"]);
});

test("unchanged rows are not rebuilt and changed rows are replaced in place", () => {
  const { container, rec, entry, builds } = setup();
  rec.reconcile("s1", [entry("u1", "a"), entry("a1", "b"), entry("t1", "c")]);
  assert.equal(builds(), 3);

  rec.reconcile("s1", [entry("u1", "a"), entry("a1", "b2"), entry("t1", "c")]);
  assert.equal(builds(), 4);
  assert.deepEqual(container.labels(), ["u1@a", "a1@b2", "t1@c"]);
});

test("stale rows are pruned and a session switch starts from an empty container", () => {
  const { container, rec, entry } = setup();
  rec.reconcile("s1", [entry("u1", "a"), entry("a1", "b")]);
  rec.reconcile("s1", [entry("a1", "b")]);
  assert.deepEqual(container.labels(), ["a1@b"]);

  rec.reconcile("s2", [entry("x1", "z")]);
  assert.deepEqual(container.labels(), ["x1@z"]);
});

test("banners prepend above the conversation", () => {
  const { container, rec, entry } = setup();
  rec.reconcile("s1", [
    entry("__onboarding__", "onboarding", { prepend: true }),
    entry("__notice__", "n1", { prepend: true }),
    entry("u1", "a"),
  ]);
  assert.deepEqual(container.labels(), ["__notice__@n1", "__onboarding__@onboarding", "u1@a"]);
});

test("toggling previously skipped rows inserts them in position instead of at the bottom", () => {
  const { container, rec, entry } = setup();
  // Initially showThinking is off: reasoning-only rows a0 and a1 are omitted.
  rec.reconcile("s1", [
    entry("__notice__", "n1", { prepend: true }),
    entry("u1", "u"),
    entry("tool1", "t"),
    entry("a2", "final"),
  ]);
  assert.deepEqual(container.labels(), ["__notice__@n1", "u1@u", "tool1@t", "a2@final"]);

  // Turning showThinking on exposes a0 at the start (below banners) and a1 mid-turn.
  rec.reconcile("s1", [
    entry("__notice__", "n1", { prepend: true }),
    entry("a0", "think0"),
    entry("u1", "u"),
    entry("a1", "think1"),
    entry("tool1", "t"),
    entry("a2", "final"),
  ]);
  assert.deepEqual(container.labels(), [
    "__notice__@n1",
    "a0@think0",
    "u1@u",
    "a1@think1",
    "tool1@t",
    "a2@final",
  ]);
});
