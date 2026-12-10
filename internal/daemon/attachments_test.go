package daemon

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestDecodePromptBlocksAttachments(t *testing.T) {
	t.Parallel()

	t.Run("text and inline text resource", func(t *testing.T) {
		p, err := decodePromptBlocks([]protocol.ContentBlock{
			{Type: protocol.ContentText, Text: "Review this page"},
			{
				Type:     protocol.ContentResource,
				MIMEType: "text/html",
				URI:      "index.html",
				Text:     `<attached_file name="index.html" mime="text/html">` + "\n<h1>Hello</h1>\n" + `</attached_file>`,
			},
		})
		if err != nil {
			t.Fatalf("decodePromptBlocks: %v", err)
		}
		if len(p.Images) != 0 {
			t.Fatalf("Images = %d, want 0", len(p.Images))
		}
		if !strings.Contains(p.Text, "Review this page") || !strings.Contains(p.Text, "<h1>Hello</h1>") {
			t.Fatalf("Text = %q", p.Text)
		}
	})

	t.Run("pdf resource routes to inline data", func(t *testing.T) {
		pdfBytes := []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n")
		p, err := decodePromptBlocks([]protocol.ContentBlock{
			{Type: protocol.ContentText, Text: "Summarize"},
			{
				Type:     protocol.ContentResource,
				MIMEType: "application/pdf",
				URI:      "report.pdf",
				Data:     base64.StdEncoding.EncodeToString(pdfBytes),
			},
		})
		if err != nil {
			t.Fatalf("decodePromptBlocks(pdf): %v", err)
		}
		if p.Text != "Summarize" {
			t.Fatalf("Text = %q, want Summarize", p.Text)
		}
		if len(p.Images) != 1 || p.Images[0].MIMEType != promptimg.MIMEPDF || !bytes.Equal(p.Images[0].Data, pdfBytes) {
			t.Fatalf("Images = %+v", p.Images)
		}
	})

	t.Run("binary resource stages file with 0600 mode and sanitizes name", func(t *testing.T) {
		attachDir := filepath.Join(t.TempDir(), "attachments")
		binPayload := []byte{0x50, 0x4b, 0x03, 0x04, 0x00, 0xff}
		p, err := decodePromptBlocksWithStager([]protocol.ContentBlock{
			{Type: protocol.ContentText, Text: "Inspect archive"},
			{
				Type:     protocol.ContentResource,
				MIMEType: "application/zip",
				URI:      "../../evil\"name.zip",
				Data:     base64.StdEncoding.EncodeToString(binPayload),
			},
		}, func(name, _ string, data []byte) (string, error) {
			return writeStagedAttachmentLocal(attachDir, name, data)
		})
		if err != nil {
			t.Fatalf("decodePromptBlocksWithStager(binary): %v", err)
		}
		if !strings.Contains(p.Text, `<attached_file name="../../evil&quot;name.zip" mime="application/zip" bytes="6" path="`) {
			t.Fatalf("Text = %q", p.Text)
		}
		entries, err := os.ReadDir(attachDir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 1 {
			t.Fatalf("staged entries = %d, want 1", len(entries))
		}
		stagedPath := filepath.Join(attachDir, entries[0].Name())
		if !strings.HasSuffix(entries[0].Name(), "-evil_name.zip") {
			t.Fatalf("staged filename = %q, want *-evil_name.zip", entries[0].Name())
		}
		got, err := os.ReadFile(stagedPath)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !bytes.Equal(got, binPayload) {
			t.Fatalf("staged content = %x, want %x", got, binPayload)
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(stagedPath)
			if err != nil {
				t.Fatalf("Stat: %v", err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("perm = %o, want 0600", info.Mode().Perm())
			}
		}
	})

	t.Run("oversize resource rejected", func(t *testing.T) {
		oversize := make([]byte, promptimg.DefaultMaxBytes+1)
		_, err := decodePromptBlocks([]protocol.ContentBlock{
			{
				Type:     protocol.ContentResource,
				MIMEType: "application/octet-stream",
				URI:      "huge.bin",
				Data:     base64.StdEncoding.EncodeToString(oversize),
			},
		})
		if err == nil {
			t.Fatal("decodePromptBlocks(oversize) succeeded, want error")
		}
	})
}

func TestStripAttachedFileBlocks(t *testing.T) {
	t.Parallel()

	raw := "Please check these files\n" +
		`<attached_file name="index.html" mime="text/html">` + "\n<!DOCTYPE html>\n" + `</attached_file>` + "\n" +
		`<attached_file name="archive.zip" mime="application/zip" bytes="120" path="/tmp/a.zip"/>`
	clean, count := stripAttachedFileBlocks(raw)
	if clean != "Please check these files" {
		t.Fatalf("clean = %q, want %q", clean, "Please check these files")
	}
	if count != 2 {
		t.Fatalf("count = %d, want 2", count)
	}
}
