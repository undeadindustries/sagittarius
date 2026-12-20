package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditTool(t *testing.T) {
	wsDir := t.TempDir()
	ws, err := NewWorkspace(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	tool := newEditTool(ws)

	tests := []struct {
		name        string
		initial     string
		path        string
		oldStr      string
		newStr      string
		replaceAll  bool
		wantContent string
		wantErr     string
	}{
		{
			name:        "exact match",
			initial:     "hello world\nthis is a test\n",
			path:        "test.txt",
			oldStr:      "this is a test",
			newStr:      "this is replaced",
			wantContent: "hello world\nthis is replaced\n",
		},
		{
			name:        "line trimmed match",
			initial:     "func foo() {\n\treturn 1\n}\n",
			path:        "test.go",
			oldStr:      "func foo() {\n    return 1\n}",
			newStr:      "func foo() {\n\treturn 2\n}",
			wantContent: "func foo() {\n\treturn 2\n}\n",
		},
		{
			name:        "whitespace normalized match",
			initial:     "a   b\t\t c\n",
			path:        "ws.txt",
			oldStr:      "a b c",
			newStr:      "x y z",
			wantContent: "x y z\n",
		},
		{
			name:        "replace all",
			initial:     "foo bar foo",
			path:        "all.txt",
			oldStr:      "foo",
			newStr:      "baz",
			replaceAll:  true,
			wantContent: "baz bar baz",
		},
		{
			name:    "identical strings",
			initial: "foo",
			path:    "err.txt",
			oldStr:  "foo",
			newStr:  "foo",
			wantErr: "old_string and new_string are identical",
		},
		{
			name:    "ambiguous match without replace_all",
			initial: "foo foo",
			path:    "ambig.txt",
			oldStr:  "foo",
			newStr:  "bar",
			wantErr: "multiple matches",
		},
		{
			name:        "create new file",
			initial:     "",
			path:        "new.txt",
			oldStr:      "",
			newStr:      "new content",
			wantContent: "new content",
		},
		{
			name:    "empty old string on existing file",
			initial: "existing",
			path:    "exists.txt",
			oldStr:  "",
			newStr:  "new content",
			wantErr: "old_string is empty but the file exists",
		},
		{
			name:        "CRLF normalization",
			initial:     "a\r\nb\r\n",
			path:        "crlf.txt",
			oldStr:      "a\nb",
			newStr:      "a\nc",
			wantContent: "a\r\nc\r\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			absPath := filepath.Join(wsDir, tt.path)
			if tt.initial != "" || (tt.initial == "" && tt.wantErr != "" && tt.oldStr == "") {
				// Create file
				_ = os.WriteFile(absPath, []byte(tt.initial), 0o644)
			}

			args := map[string]any{
				ParamFilePath:      tt.path,
				EditParamOldString: tt.oldStr,
				EditParamNewString: tt.newStr,
			}
			if tt.replaceAll {
				args[EditParamReplaceAll] = true
			}

			_, err := tool.Execute(context.Background(), args)

			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tt.wantErr)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				got, _ := os.ReadFile(absPath)
				if string(got) != tt.wantContent {
					t.Errorf("content = %q, want %q", string(got), tt.wantContent)
				}
			}
		})
	}
}

func TestEditTool_ZeroByteExistingFileWithEmptyOldString(t *testing.T) {
	t.Parallel()
	wsDir := t.TempDir()
	ws, err := NewWorkspace(wsDir)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}
	tool := newEditTool(ws)

	absPath := filepath.Join(wsDir, "empty.txt")
	if err := os.WriteFile(absPath, nil, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, err = tool.Execute(context.Background(), map[string]any{
		ParamFilePath:      "empty.txt",
		EditParamOldString: "",
		EditParamNewString: "populated\n",
	})
	if err != nil {
		t.Fatalf("edit 0-byte file with empty old_string: %v", err)
	}
	got, err := os.ReadFile(absPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "populated\n" {
		t.Fatalf("content = %q, want %q", string(got), "populated\n")
	}
}

func TestTryWhitespaceNormalizedMatch_BoundsLargeInput(t *testing.T) {
	t.Parallel()
	big := make([]byte, maxWhitespaceMatchBytes+100)
	for i := range big {
		big[i] = 'a'
	}
	if _, ok := tryWhitespaceNormalizedMatch(string(big), string(big), false); ok {
		t.Fatal("expected oversized oldStr to be rejected by tryWhitespaceNormalizedMatch")
	}
}

func TestEditToolUnicodeMatchAndMissHints(t *testing.T) {
	t.Parallel()

	t.Run("matches smart quotes and em dashes verbatim", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := filepath.Join(dir, "doc.txt")
		if err := os.WriteFile(p, []byte("msg := \u201chello \u2014 world\u201d\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ws, err := NewWorkspace(dir)
		if err != nil {
			t.Fatal(err)
		}
		tool := newEditTool(ws)
		_, err = tool.Execute(context.Background(), map[string]any{
			ParamFilePath:      "doc.txt",
			EditParamOldString: `msg := "hello - world"`,
			EditParamNewString: `msg := "updated"`,
		})
		if err != nil {
			t.Fatalf("expected unicode normalized edit to succeed: %v", err)
		}
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "msg := \"updated\"\n" {
			t.Fatalf("content = %q, want updated", string(got))
		}
	})

	t.Run("miss hint detects already applied edit", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := filepath.Join(dir, "file.go")
		if err := os.WriteFile(p, []byte("func alreadyUpdatedFunction() { return }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ws, err := NewWorkspace(dir)
		if err != nil {
			t.Fatal(err)
		}
		tool := newEditTool(ws)
		_, err = tool.Execute(context.Background(), map[string]any{
			ParamFilePath:      "file.go",
			EditParamOldString: "func oldMissingFunction() { return }",
			EditParamNewString: "func alreadyUpdatedFunction() { return }",
		})
		if err == nil || !strings.Contains(err.Error(), "already be applied") {
			t.Fatalf("expected already-applied hint, got %v", err)
		}
	})

	t.Run("miss hint votes closest region", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		p := filepath.Join(dir, "app.go")
		content := "line one\nalpha := 1\nbeta := 2\ngamma := 3\nomega := 4\n"
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		ws, err := NewWorkspace(dir)
		if err != nil {
			t.Fatal(err)
		}
		tool := newEditTool(ws)
		_, err = tool.Execute(context.Background(), map[string]any{
			ParamFilePath:      "app.go",
			EditParamOldString: "alpha := 1\nbeta := 999\ngamma := 3",
			EditParamNewString: "alpha := 10",
		})
		if err == nil || !strings.Contains(err.Error(), "closest region") || !strings.Contains(err.Error(), "3: beta := 2") {
			t.Fatalf("expected voting miss hint showing line 3, got %v", err)
		}
	})

	t.Run("single-line edit on CRLF file preserves CRLF in multi-line replacement", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "crlf_single.txt"), []byte("foo\r\nbar\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ws, err := NewWorkspace(dir)
		if err != nil {
			t.Fatal(err)
		}
		tool := newEditTool(ws)
		_, err = tool.Execute(context.Background(), map[string]any{
			ParamFilePath:      "crlf_single.txt",
			EditParamOldString: "foo",
			EditParamNewString: "foo\nbaz",
		})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(dir, "crlf_single.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "foo\r\nbaz\r\nbar\r\n" {
			t.Fatalf("got %q, want CRLF preserved", string(got))
		}
	})

	t.Run("ambiguous match on CRLF file preserves multiple-matches error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "crlf_dup.txt"), []byte("x := 1\r\ny := 2\r\nx := 1\r\ny := 2\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ws, err := NewWorkspace(dir)
		if err != nil {
			t.Fatal(err)
		}
		tool := newEditTool(ws)
		_, err = tool.Execute(context.Background(), map[string]any{
			ParamFilePath:      "crlf_dup.txt",
			EditParamOldString: "x := 1\ny := 2",
			EditParamNewString: "x := 9\ny := 9",
		})
		if err == nil || !strings.Contains(err.Error(), "found multiple matches") {
			t.Fatalf("expected multiple-matches error on CRLF file, got %v", err)
		}
	})
}
