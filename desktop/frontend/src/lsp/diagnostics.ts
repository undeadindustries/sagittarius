/**
 * Diagnostic cleanup for editors losing their language-server binding.
 *
 * Lives in its own module (imported only by the lazy manager chunk) so it can
 * be unit-tested without the Wails bridge.
 */

import { diagnosticCount, setDiagnostics } from "@codemirror/lint";
import type { EditorState, StateEffect } from "@codemirror/state";

/**
 * Effects that drop every diagnostic from `state`. lsp-client publishes
 * diagnostics through @codemirror/lint, whose state lives at the top level of
 * the editor, outside the compartment the client extension sits in. Removing
 * the client therefore leaves its squiggles behind unless they are cleared in
 * the same transaction. Returns nothing when there is nothing to clear, so a
 * file that never had diagnostics does not get the lint extension injected.
 */
export function clearDiagnosticsEffects(state: EditorState): readonly StateEffect<unknown>[] {
  if (diagnosticCount(state) === 0) return [];
  const effects = setDiagnostics(state, []).effects;
  if (!effects) return [];
  return Array.isArray(effects) ? effects : [effects as StateEffect<unknown>];
}
