package diff

import (
	"errors"
	"strings"
	"testing"
)

func TestApplyByteExactEdgeCases(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		before string
		after  string
	}{
		{"crlf preserved", "one\r\ntwo\r\nthree\r\n", "one\r\nTWO\r\nthree\r\n"},
		{"bom preserved", "\xef\xbb\xbfalpha\nbeta\n", "\xef\xbb\xbfalpha\nBETA\n"},
		{"add trailing newline", "alpha\nbeta", "alpha\nbeta\n"},
		{"remove trailing newline", "alpha\nbeta\n", "alpha\nbeta"},
		{"no trailing newline both", "a\nb\nc", "a\nB\nc"},
		{"empty to non-empty", "", "hello\nworld"},
		{"non-empty to empty", "hello\nworld\n", ""},
		{"delete first line", "first\nsecond\nthird\n", "second\nthird\n"},
		{"delete last line", "first\nsecond\nthird\n", "first\nsecond\n"},
		{"insert at start", "second\nthird\n", "first\nsecond\nthird\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			hunks, err := Hunks(tt.before, tt.after, DefaultContext)
			if err != nil {
				t.Fatalf("Hunks: %v", err)
			}
			if len(hunks) == 0 {
				t.Fatalf("expected non-empty hunks for %q -> %q", tt.before, tt.after)
			}
			fwd, err := ForwardApply(tt.before, hunks)
			if err != nil {
				t.Fatalf("ForwardApply: %v", err)
			}
			if fwd != tt.after {
				t.Fatalf("ForwardApply = %q, want %q", fwd, tt.after)
			}
			rev, err := ReverseApply(tt.after, hunks)
			if err != nil {
				t.Fatalf("ReverseApply: %v", err)
			}
			if rev != tt.before {
				t.Fatalf("ReverseApply = %q, want %q", rev, tt.before)
			}
		})
	}
}

func TestSubsetHunkReverseAndForwardApply(t *testing.T) {
	t.Parallel()

	before := strings.Join([]string{
		"1", "2", "3", "4", "5", "6", "7", "8", "9", "10",
		"11", "12", "13", "14", "15", "16", "17", "18", "19", "20",
	}, "\n") + "\n"
	after := strings.Join([]string{
		"1", "TWO", "3", "4", "5", "6", "7", "8", "9", "10",
		"11", "12", "13", "14", "15", "16", "17", "18", "NINETEEN", "20",
	}, "\n") + "\n"

	hunks, err := Hunks(before, after, DefaultContext)
	if err != nil {
		t.Fatalf("Hunks: %v", err)
	}
	if len(hunks) != 2 {
		t.Fatalf("got %d hunks, want 2", len(hunks))
	}

	// Reject only hunk 0: line 2 reverts to "2", line 19 stays "NINETEEN".
	partialRev, err := ReverseApply(after, []Hunk{hunks[0]})
	if err != nil {
		t.Fatalf("ReverseApply(hunk 0): %v", err)
	}
	if !strings.Contains(partialRev, "\n2\n") || !strings.Contains(partialRev, "\nNINETEEN\n") {
		t.Fatalf("unexpected partial reverse:\n%s", partialRev)
	}

	// Accept only hunk 1: base advances line 19 to "NINETEEN", leaving hunk 0 pending.
	partialFwd, err := ForwardApply(before, []Hunk{hunks[1]})
	if err != nil {
		t.Fatalf("ForwardApply(hunk 1): %v", err)
	}
	remaining, err := Hunks(partialFwd, after, DefaultContext)
	if err != nil {
		t.Fatalf("Hunks remaining: %v", err)
	}
	if len(remaining) != 1 || remaining[0].OldStart != hunks[0].OldStart {
		t.Fatalf("unexpected remaining hunks: %+v", remaining)
	}
}

func TestApplyMismatchErrors(t *testing.T) {
	t.Parallel()

	hunks, err := Hunks("a\nb\nc\n", "a\nB\nc\n", DefaultContext)
	if err != nil {
		t.Fatalf("Hunks: %v", err)
	}
	if _, err := ReverseApply("a\nX\nc\n", hunks); !errors.Is(err, ErrHunkMismatch) {
		t.Fatalf("ReverseApply on drifted file: err=%v, want ErrHunkMismatch", err)
	}
	if _, err := ForwardApply("a\nX\nc\n", hunks); !errors.Is(err, ErrHunkMismatch) {
		t.Fatalf("ForwardApply on drifted base: err=%v, want ErrHunkMismatch", err)
	}
}

func TestComputeHunkIDStability(t *testing.T) {
	t.Parallel()
	hunks, err := Hunks("a\nb\nc\n", "a\nB\nc\n", DefaultContext)
	if err != nil || len(hunks) != 1 {
		t.Fatalf("Hunks: %v (len=%d)", err, len(hunks))
	}
	id1 := ComputeHunkID("foo.go", hunks[0])
	id2 := ComputeHunkID("foo.go", hunks[0])
	idOtherFile := ComputeHunkID("bar.go", hunks[0])
	if len(id1) != 12 || id1 != id2 {
		t.Fatalf("unstable id: %q vs %q", id1, id2)
	}
	if id1 == idOtherFile {
		t.Fatalf("expected distinct IDs across paths, both %q", id1)
	}
}

func FuzzReverseApply(f *testing.F) {
	f.Add("a\nb\nc\n", "a\nB\nc\n")
	f.Add("one\r\ntwo\r\n", "one\r\nTWO\r\nthree")
	f.Add("", "hello")
	f.Add("hello\n", "")
	f.Add("\xef\xbb\xbfa\nb", "\xef\xbb\xbfa\nb\n")

	f.Fuzz(func(t *testing.T, before, after string) {
		// Keep fuzz inputs modest so each iteration stays sub-millisecond.
		if len(before) > 8192 || len(after) > 8192 {
			return
		}
		hunks, err := Hunks(before, after, DefaultContext)
		if errors.Is(err, ErrTooLarge) {
			return
		}
		if err != nil {
			t.Fatalf("Hunks err: %v", err)
		}
		fwd, err := ForwardApply(before, hunks)
		if err != nil {
			t.Fatalf("ForwardApply err: %v", err)
		}
		if fwd != after {
			t.Fatalf("ForwardApply mismatch: got %q want %q", fwd, after)
		}
		rev, err := ReverseApply(after, hunks)
		if err != nil {
			t.Fatalf("ReverseApply err: %v", err)
		}
		if rev != before {
			t.Fatalf("ReverseApply mismatch: got %q want %q", rev, before)
		}
		// Reverse-applying each individual hunk must succeed on after.
		for idx, h := range hunks {
			if _, err := ReverseApply(after, []Hunk{h}); err != nil {
				t.Fatalf("ReverseApply single hunk %d failed: %v", idx, err)
			}
			if _, err := ForwardApply(before, []Hunk{h}); err != nil {
				t.Fatalf("ForwardApply single hunk %d failed: %v", idx, err)
			}
		}
	})
}
