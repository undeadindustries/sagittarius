package diff

import (
	"testing"
)

func TestParseUnifiedMultiFileAndAdversarialContent(t *testing.T) {
	t.Parallel()

	sample := "" +
		"diff --git a/hello.go b/hello.go\n" +
		"index 1111111..2222222 100644\n" +
		"--- a/hello.go\n" +
		"+++ b/hello.go\n" +
		"@@ -1,3 +1,4 @@\n" +
		" package main\n" +
		"-// old\n" +
		"+// new\n" +
		"+diff --git a/spoofed.go b/spoofed.go\n" +
		" func main() {}\n" +
		"\\ No newline at end of file\n" +
		"diff --git a/added.txt b/added.txt\n" +
		"new file mode 100644\n" +
		"--- /dev/null\n" +
		"+++ b/added.txt\n" +
		"@@ -0,0 +1,2 @@\n" +
		"+first\n" +
		"+second\n" +
		"diff --git a/gone.txt b/gone.txt\n" +
		"deleted file mode 100644\n" +
		"--- a/gone.txt\n" +
		"+++ /dev/null\n" +
		"@@ -1 +0,0 @@\n" +
		"-bye\n" +
		"diff --git a/img.png b/img.png\n" +
		"Binary files a/img.png and b/img.png differ\n" +
		"diff --git a/old name.txt b/new name.txt\n" +
		"similarity index 100%\n" +
		"rename from old name.txt\n" +
		"rename to new name.txt\n"

	files := ParseUnified(sample)
	if len(files) != 5 {
		t.Fatalf("got %d files, want 5: %+v", len(files), files)
	}

	if files[0].Path != "hello.go" || files[0].Status != "modified" || len(files[0].Hunks) != 1 {
		t.Fatalf("file[0] unexpected: %+v", files[0])
	}
	h0 := files[0].Hunks[0]
	if len(h0.Lines) != 5 || !h0.Lines[4].NoNewline {
		t.Fatalf("file[0] hunk lines unexpected: %+v", h0.Lines)
	}
	if h0.Lines[3].Op != '+' || h0.Lines[3].Text != "diff --git a/spoofed.go b/spoofed.go" {
		t.Fatalf("adversarial hunk line misinterpreted: %+v", h0.Lines[3])
	}

	if files[1].Path != "added.txt" || files[1].Status != "added" || len(files[1].Hunks) != 1 {
		t.Fatalf("file[1] unexpected: %+v", files[1])
	}
	if files[2].Path != "gone.txt" || files[2].Status != "deleted" || len(files[2].Hunks) != 1 {
		t.Fatalf("file[2] unexpected: %+v", files[2])
	}
	if files[3].Path != "img.png" || !files[3].Binary {
		t.Fatalf("file[3] unexpected: %+v", files[3])
	}
	if files[4].Path != "new name.txt" || files[4].OldPath != "old name.txt" || files[4].Status != "renamed" {
		t.Fatalf("file[4] unexpected: %+v", files[4])
	}
}

func TestParseUnifiedBinaryPathContainingSpaceBSlash(t *testing.T) {
	t.Parallel()
	raw := "diff --git a/dir b/logo.png b/dir b/logo.png\nBinary files a/dir b/logo.png and b/dir b/logo.png differ\n"
	files := ParseUnified(raw)
	if len(files) != 1 || files[0].Path != "dir b/logo.png" || !files[0].Binary {
		t.Fatalf("unexpected parsed binary file with ' b/' in path: %+v", files)
	}
}

func TestParseUnifiedRoundTripsFormatHunks(t *testing.T) {
	t.Parallel()
	before := "alpha\nbeta\ngamma"
	after := "alpha\nBETA\ngamma\n"
	raw := UnifiedDiff(before, after, "dir/file.txt")
	files := ParseUnified(raw)
	if len(files) != 1 || files[0].Path != "dir/file.txt" {
		t.Fatalf("unexpected parsed files: %+v", files)
	}
	rev, err := ReverseApply(after, files[0].Hunks)
	if err != nil || rev != before {
		t.Fatalf("round-trip ReverseApply err=%v got=%q want=%q", err, rev, before)
	}
}

func FuzzParseUnified(f *testing.F) {
	f.Add("diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1,1 +1,1 @@\n-x\n+y\n")
	f.Add("diff --git \"a/foo\\tbar\" \"b/foo\\tbar\"\nBinary files differ\n")
	f.Add("--- a/x\n+++ b/x\n@@ -0,0 +1 @@\n+hi\n\\ No newline at end of file\n")
	f.Fuzz(func(t *testing.T, in string) {
		if len(in) > 32768 {
			return
		}
		_ = ParseUnified(in)
	})
}
