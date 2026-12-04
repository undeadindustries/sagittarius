/**
 * Prompt-history navigator matching internal/ui/bubbletea/inputhistory.go.
 * Messages are stored chronologically (oldest first); index -1 represents
 * the active composer draft and 0..len-1 walks backwards from the most recent
 * submitted prompt, preserving edits made at each level during a session.
 */
export class InputHistory {
  private messages: string[] = [];
  private index = -1;
  private cache = new Map<number, string>();

  public record(msg: string): void {
    const trimmed = msg.trim();
    if (!trimmed) {
      this.reset();
      return;
    }
    const last = this.messages[this.messages.length - 1];
    if (last !== trimmed) {
      this.messages.push(trimmed);
    }
    this.reset();
  }

  public reset(): void {
    this.index = -1;
    this.cache.clear();
  }

  public up(current: string): string | null {
    if (this.messages.length === 0 || this.index >= this.messages.length - 1) {
      return null;
    }
    this.cache.set(this.index, current);
    this.index++;
    return this.entry(this.index);
  }

  public down(current: string): string | null {
    if (this.index === -1) {
      return null;
    }
    this.cache.set(this.index, current);
    this.index--;
    return this.entry(this.index);
  }

  private entry(idx: number): string {
    const cached = this.cache.get(idx);
    if (cached !== undefined) {
      return cached;
    }
    if (idx < 0 || idx >= this.messages.length) {
      return "";
    }
    return this.messages[this.messages.length - 1 - idx] ?? "";
  }
}
