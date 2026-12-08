package diff

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

func TestMyersOptimalityAndRoundTrip(t *testing.T) {
	t.Parallel()

	// Reference O(n*m) LCS length for small inputs to prove Myers finds a
	// minimum-edit-distance script.
	lcsLen := func(a, b []string) int {
		dp := make([][]int, len(a)+1)
		for i := range dp {
			dp[i] = make([]int, len(b)+1)
		}
		for i := len(a) - 1; i >= 0; i-- {
			for j := len(b) - 1; j >= 0; j-- {
				if a[i] == b[j] {
					dp[i][j] = dp[i+1][j+1] + 1
				} else if dp[i+1][j] >= dp[i][j+1] {
					dp[i][j] = dp[i+1][j]
				} else {
					dp[i][j] = dp[i][j+1]
				}
			}
		}
		return dp[0][0]
	}

	rng := rand.New(rand.NewSource(42))
	alphabet := []string{"a\n", "b\n", "c\n", "d\n", "e"}
	for trial := 0; trial < 300; trial++ {
		n := rng.Intn(18)
		m := rng.Intn(18)
		var sbA, sbB strings.Builder
		for i := 0; i < n; i++ {
			sbA.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		for j := 0; j < m; j++ {
			sbB.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		before, after := sbA.String(), sbB.String()
		a := splitRawLines(before)
		b := splitRawLines(after)
		ops, err := myersOps(a, b)
		if err != nil {
			t.Fatalf("trial %d: unexpected error: %v", trial, err)
		}

		// Verify edit distance equals n + m - 2*LCS(a, b).
		edits := 0
		for _, op := range ops {
			if op.kind != opEqual {
				edits++
			}
		}
		wantEdits := len(a) + len(b) - 2*lcsLen(a, b)
		if edits != wantEdits {
			t.Fatalf("trial %d: edits=%d want=%d (len a=%d len b=%d)", trial, edits, wantEdits, len(a), len(b))
		}

		for _, ctx := range []int{0, 1, 3} {
			hunks, err := Hunks(before, after, ctx)
			if err != nil {
				t.Fatalf("trial %d ctx=%d: Hunks err=%v", trial, ctx, err)
			}
			gotAfter, err := ForwardApply(before, hunks)
			if err != nil || gotAfter != after {
				t.Fatalf("trial %d ctx=%d: ForwardApply err=%v got=%q want=%q", trial, ctx, err, gotAfter, after)
			}
			gotBefore, err := ReverseApply(after, hunks)
			if err != nil || gotBefore != before {
				t.Fatalf("trial %d ctx=%d: ReverseApply err=%v got=%q want=%q", trial, ctx, err, gotBefore, before)
			}
		}
	}
}

func TestMyersBudgets(t *testing.T) {
	t.Parallel()

	t.Run("max diff lines", func(t *testing.T) {
		t.Parallel()
		big := strings.Repeat("x\n", MaxDiffLines/2+5)
		_, err := Hunks(big, big+"y\n", DefaultContext)
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("got err=%v want ErrTooLarge", err)
		}
	})

	t.Run("max diff edits", func(t *testing.T) {
		t.Parallel()
		var a, b strings.Builder
		for i := 0; i < MaxDiffEdits/2+50; i++ {
			fmt.Fprintf(&a, "old-%d\n", i)
			fmt.Fprintf(&b, "new-%d\n", i)
		}
		_, err := Hunks(a.String(), b.String(), DefaultContext)
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("got err=%v want ErrTooLarge", err)
		}
		if _, ok := ChangedLines(a.String(), b.String()); ok {
			t.Fatalf("ChangedLines ok=true, want false when edit budget exceeded")
		}
	})

	t.Run("50k lines with scattered edits stays fast and bounded", func(t *testing.T) {
		t.Parallel()
		const n = 50_000
		linesA := make([]string, n)
		linesB := make([]string, n)
		for i := 0; i < n; i++ {
			line := fmt.Sprintf("line %05d content\n", i)
			linesA[i] = line
			linesB[i] = line
		}
		for _, idx := range []int{10, 5000, 25000, 49990} {
			linesB[idx] = fmt.Sprintf("CHANGED %05d content\n", idx)
		}
		before := strings.Join(linesA, "")
		after := strings.Join(linesB, "")
		hunks, err := Hunks(before, after, DefaultContext)
		if err != nil {
			t.Fatalf("50k Hunks err=%v", err)
		}
		if len(hunks) != 4 {
			t.Fatalf("got %d hunks, want 4", len(hunks))
		}
		rev, err := ReverseApply(after, hunks)
		if err != nil || rev != before {
			t.Fatalf("50k ReverseApply failed: err=%v equal=%v", err, rev == before)
		}
	})
}

func BenchmarkHunks50k(b *testing.B) {
	const n = 50_000
	linesA := make([]string, n)
	linesB := make([]string, n)
	for i := 0; i < n; i++ {
		line := fmt.Sprintf("line %05d content here\n", i)
		linesA[i] = line
		linesB[i] = line
	}
	for _, idx := range []int{10, 5000, 12345, 25000, 37500, 49990} {
		linesB[idx] = fmt.Sprintf("MODIFIED %05d content here\n", idx)
	}
	before := strings.Join(linesA, "")
	after := strings.Join(linesB, "")

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		hunks, err := Hunks(before, after, DefaultContext)
		if err != nil || len(hunks) != 6 {
			b.Fatalf("unexpected result: len=%d err=%v", len(hunks), err)
		}
	}
}
