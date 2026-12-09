/**
 * Transport between @codemirror/lsp-client and the daemon's lsp/* relay.
 *
 * Outgoing messages go through the Wails bridge (LSPSend); incoming ones
 * arrive as lsp_message daemon events and are delivered by the session
 * manager. The module takes the send function by injection so it never
 * imports rpc.ts (which drags in the Wails runtime) and stays unit-testable.
 */

/** Matches pkg/protocol MaxLSPClientMessageBytes; larger messages are rejected by the daemon anyway. */
export const MAX_LSP_CLIENT_MESSAGE_BYTES = 2 << 20;

/** Thrown to onFailure when a message would exceed the daemon's per-message budget. */
export class LspMessageTooLargeError extends Error {
  public readonly bytes: number;
  /** The refused message, so the session can tell which document it carried. */
  public readonly payload: string;

  constructor(bytes: number, payload: string) {
    super(`language server message too large (${bytes} bytes)`);
    this.name = "LspMessageTooLargeError";
    this.bytes = bytes;
    this.payload = payload;
  }
}

type MessageHandler = (value: string) => void;

const utf8 = new TextEncoder();

/**
 * Structural implementation of lsp-client's Transport interface.
 *
 * Sends are serialized on a promise chain: Wails bridge calls are independent
 * async requests that can complete out of order, and LSP requires didChange
 * notifications to reach the server in version order. The terminal tab uses
 * the same pattern for PTY writes.
 *
 * After close(), send() drops silently instead of throwing, and so do sends
 * that were queued but not yet handed to the bridge. lsp-client calls
 * transport.send inside promise callbacks for notifications (didClose during
 * teardown, for example) where a throw would surface as an unhandled
 * rejection; the session is already gone, so dropping is the correct outcome.
 */
export class RelayTransport {
  private readonly sendRaw: (message: string) => Promise<unknown>;
  private readonly onFailure: (err: unknown) => void;
  private readonly handlers = new Set<MessageHandler>();
  private chain: Promise<void> = Promise.resolve();
  private closed = false;

  constructor(sendRaw: (message: string) => Promise<unknown>, onFailure: (err: unknown) => void) {
    this.sendRaw = sendRaw;
    this.onFailure = onFailure;
  }

  public get isClosed(): boolean {
    return this.closed;
  }

  public send(message: string): void {
    if (this.closed) return;
    // Cheap length pre-check: UTF-8 is at most 3 bytes per UTF-16 unit.
    if (message.length * 3 > MAX_LSP_CLIENT_MESSAGE_BYTES) {
      const bytes = utf8.encode(message).byteLength;
      if (bytes > MAX_LSP_CLIENT_MESSAGE_BYTES) {
        // Report on the chain, never synchronously: send() can run inside an
        // editor update, and the failure path reconfigures editors.
        const err = new LspMessageTooLargeError(bytes, message);
        this.chain = this.chain.then(() => this.fail(err));
        return;
      }
    }
    // The rejection handler sits after sendRaw (sync throws included) so one
    // failed send never wedges the chain for later messages. Messages still
    // queued when the transport closes are dropped: their session is gone.
    this.chain = this.chain
      .then(() => (this.closed ? undefined : this.sendRaw(message)))
      .then(
        () => undefined,
        (err: unknown) => this.fail(err),
      );
  }

  public subscribe(handler: MessageHandler): void {
    this.handlers.add(handler);
  }

  public unsubscribe(handler: MessageHandler): void {
    this.handlers.delete(handler);
  }

  /** Delivers one raw server message to subscribers; no-op after close. */
  public deliver(message: string): void {
    if (this.closed) return;
    for (const handler of [...this.handlers]) {
      try {
        handler(message);
      } catch (err) {
        // A malformed server message must not break delivery of the next one.
        console.warn("[lsp] dropped unreadable server message", err);
      }
    }
  }

  /** Waits for every queued send to settle (tests and orderly shutdown). */
  public flush(): Promise<void> {
    return this.chain;
  }

  public close(): void {
    this.closed = true;
    this.handlers.clear();
  }

  private fail(err: unknown): void {
    if (this.closed) return;
    try {
      this.onFailure(err);
    } catch (cbErr) {
      console.error("[lsp] transport failure handler threw", cbErr);
    }
  }
}
