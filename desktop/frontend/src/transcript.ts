/**
 * Keyed, signature-checked reconciliation of transcript entries into a
 * container. It lives apart from the Workspace so the duplicate-transcript
 * regression (a resync clearing only the cache and appending every item a
 * second time) is testable under `node --test` without a browser DOM.
 */

/** The child-node surface the reconciler touches; DOM elements satisfy it. */
export interface ChildLike<N> {
  remove(): void;
  replaceWith(node: N): void;
}

/** The container surface the reconciler touches; DOM elements satisfy it. */
export interface ContainerLike<N> {
  appendChild(node: N): unknown;
  prepend(node: N): void;
}

/**
 * One renderable transcript row. build runs only when the row is new or its
 * signature changed, so unchanged rows cost a string compare per render.
 */
export interface TranscriptEntry<N> {
  id: string;
  signature: string;
  build: () => N;
  /** Banners sit above the conversation; everything else appends. */
  prepend?: boolean;
}

interface CachedNode<N> {
  node: N;
  signature: string;
}

export class TranscriptReconciler<N extends ChildLike<N>> {
  private readonly container: ContainerLike<N>;
  private readonly clearContainer: () => void;
  private readonly cache = new Map<string, CachedNode<N>>();
  private sessionId = "";

  constructor(container: ContainerLike<N>, clearContainer: () => void) {
    this.container = container;
    this.clearContainer = clearContainer;
  }

  /**
   * Forces the next reconcile to clear the container and rebuild every row.
   * Clearing the cache alone would leave the old nodes mounted and append a
   * second copy of each one.
   */
  reset(): void {
    this.sessionId = "";
    this.cache.clear();
  }

  /**
   * Brings the container in line with entries for sessionId: switching
   * sessions (or after reset) rebuilds from empty, stale rows are removed, and
   * changed rows are replaced in place.
   */
  reconcile(sessionId: string, entries: readonly TranscriptEntry<N>[]): void {
    if (this.sessionId !== sessionId) {
      this.clearContainer();
      this.cache.clear();
      this.sessionId = sessionId;
    }

    const valid = new Set<string>();
    for (const e of entries) valid.add(e.id);
    for (const [id, cached] of this.cache) {
      if (!valid.has(id)) {
        cached.node.remove();
        this.cache.delete(id);
      }
    }

    for (const e of entries) {
      const cached = this.cache.get(e.id);
      if (cached && cached.signature === e.signature) continue;
      const built = e.build();
      if (cached) {
        cached.node.replaceWith(built);
      } else if (e.prepend) {
        this.container.prepend(built);
      } else {
        this.container.appendChild(built);
      }
      this.cache.set(e.id, { node: built, signature: e.signature });
    }
  }
}
