package selfupdate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestInstallEndToEnd(t *testing.T) {
	dir := t.TempDir()

	archivePath := createTestArchive(t, dir)
	content, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}

	h := sha256.New()
	h.Write(content)
	hash := fmt.Sprintf("%x", h.Sum(nil))

	assetName := AssetName("v1.0.0", runtime.GOOS, runtime.GOARCH)
	sumsContent := fmt.Sprintf("%s  %s\n", hash, assetName)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/fake/repo/releases/latest" || r.URL.Path == "/repos/undeadindustries/sagittarius/releases/latest" {
			w.Header().Set("Content-Type", "application/json")
			rel := Release{
				TagName: "v1.0.0",
				HTMLURL: "http://example.com",
				Assets: []Asset{
					{Name: assetName, BrowserDownloadURL: "http://" + r.Host + "/" + assetName},
					{Name: "checksums.txt", BrowserDownloadURL: "http://" + r.Host + "/checksums.txt"},
				},
			}
			_ = json.NewEncoder(w).Encode(rel)
			return
		}
		if r.URL.Path == "/"+assetName {
			_, _ = w.Write(content)
			return
		}
		if r.URL.Path == "/checksums.txt" {
			_, _ = w.Write([]byte(sumsContent))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	originalBaseURL := githubBaseURL
	githubBaseURL = srv.URL
	defer func() { githubBaseURL = originalBaseURL }()

	targetBin := filepath.Join(dir, "target_bin")
	if err := os.WriteFile(targetBin, []byte("old content"), 0755); err != nil {
		t.Fatal(err)
	}

	opts := InstallOptions{
		Repo:           "fake/repo",
		CurrentVersion: "v0.9.0",
		TargetPath:     targetBin,
	}

	res, err := Install(context.Background(), opts)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	if res.Version != "v1.0.0" {
		t.Errorf("expected version v1.0.0, got %s", res.Version)
	}

	newContent, err := os.ReadFile(targetBin)
	if err != nil {
		t.Fatal(err)
	}
	if string(newContent) != "fake binary content" {
		t.Errorf("target binary not replaced correctly, got %q", string(newContent))
	}
}

func TestReplaceBinaryPermissionError(t *testing.T) {
	dir := t.TempDir()
	targetDir := filepath.Join(dir, "readonly_dir")
	if err := os.Mkdir(targetDir, 0755); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(targetDir, "bin")
	if err := os.WriteFile(targetPath, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	// Make dir read-only so rename/create fails
	if err := os.Chmod(targetDir, 0555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(targetDir, 0755) }() // cleanup

	newBin := filepath.Join(dir, "newbin")
	if err := os.WriteFile(newBin, []byte("new"), 0755); err != nil {
		t.Fatal(err)
	}

	err := ReplaceBinary(newBin, targetPath)
	if err == nil {
		t.Fatal("expected error replacing binary in readonly dir")
	}
}

func TestInstallAndReplaceRejectMacAppBundlePaths(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "Sagittarius.app", "Contents", "Helpers", "sagittarius")
	if err := os.MkdirAll(filepath.Dir(helper), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helper, []byte("bundled"), 0o755); err != nil {
		t.Fatal(err)
	}
	newBin := filepath.Join(dir, "new-sagittarius")
	if err := os.WriteFile(newBin, []byte("replacement"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := ReplaceBinary(newBin, helper); !errors.Is(err, ErrAppBundleTarget) {
		t.Fatalf("ReplaceBinary err = %v, want ErrAppBundleTarget", err)
	}
	if _, err := Install(context.Background(), InstallOptions{
		Repo:           "fake/repo",
		CurrentVersion: "v0.9.0",
		TargetPath:     helper,
	}); !errors.Is(err, ErrAppBundleTarget) {
		t.Fatalf("Install err = %v, want ErrAppBundleTarget", err)
	}
	got, _ := os.ReadFile(helper)
	if string(got) != "bundled" {
		t.Fatalf("bundle helper was mutated despite rejection: %q", string(got))
	}
}

func TestPermissionErrorUnwrapsAndFormats(t *testing.T) {
	inner := errors.New("permission denied")
	err := &PermissionError{
		Path:       "/usr/local/bin",
		TargetPath: "/usr/local/bin/sagittarius",
		Version:    "v0.30.2",
		Err:        inner,
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("PermissionError did not unwrap to fs.ErrPermission")
	}
	if !errors.Is(err, inner) {
		t.Fatalf("PermissionError did not unwrap to inner error")
	}
	var permErr *PermissionError
	if !errors.As(err, &permErr) || permErr.Version != "v0.30.2" {
		t.Fatalf("errors.As(PermissionError) failed: %+v", permErr)
	}
	if !strings.Contains(err.Error(), "sudo /usr/local/bin/sagittarius --self-update") {
		t.Fatalf("Error() = %q, want sudo guidance with target path", err.Error())
	}
}

func TestInstallFailsFastOnReadOnlyDirBeforeDownload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory chmod permission test")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses 0555 directory permission checks")
	}

	dir := t.TempDir()
	targetDir := filepath.Join(dir, "ro-bin")
	if err := os.Mkdir(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetBin := filepath.Join(targetDir, "sagittarius")
	if err := os.WriteFile(targetBin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(targetDir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(targetDir, 0o755) }()

	assetName := AssetName("v1.0.0", runtime.GOOS, runtime.GOARCH)
	var downloadRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/fake/repo/releases/latest" {
			w.Header().Set("Content-Type", "application/json")
			rel := Release{
				TagName: "v1.0.0",
				HTMLURL: "http://example.com",
				Assets: []Asset{
					{Name: assetName, BrowserDownloadURL: "http://" + r.Host + "/" + assetName},
					{Name: "checksums.txt", BrowserDownloadURL: "http://" + r.Host + "/checksums.txt"},
				},
			}
			_ = json.NewEncoder(w).Encode(rel)
			return
		}
		downloadRequests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	origBase := githubBaseURL
	githubBaseURL = srv.URL
	defer func() { githubBaseURL = origBase }()

	_, err := Install(context.Background(), InstallOptions{
		Repo:           "fake/repo",
		CurrentVersion: "v0.9.0",
		TargetPath:     targetBin,
	})
	if err == nil {
		t.Fatal("expected PermissionError, got nil")
	}
	var permErr *PermissionError
	if !errors.As(err, &permErr) {
		t.Fatalf("expected *PermissionError, got %T: %v", err, err)
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("expected errors.Is(err, fs.ErrPermission)")
	}
	if permErr.Version != "v1.0.0" {
		t.Fatalf("permErr.Version = %q, want v1.0.0", permErr.Version)
	}
	if permErr.TargetPath != targetBin {
		t.Fatalf("permErr.TargetPath = %q, want %q", permErr.TargetPath, targetBin)
	}
	if got := downloadRequests.Load(); got != 0 {
		t.Fatalf("archive download requests = %d, want 0 (should fail fast before download)", got)
	}
}

func TestValidateSudoTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		if _, err := ValidateSudoTarget(`C:\sagittarius.exe`); err == nil {
			t.Fatal("expected error on Windows")
		}
		return
	}

	dir := t.TempDir()
	goodBin := filepath.Join(dir, "sagittarius")
	if err := os.WriteFile(goodBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	wrongName := filepath.Join(dir, "sh")
	if err := os.WriteFile(wrongName, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	nonExec := filepath.Join(dir, "nonexec", "sagittarius")
	if err := os.MkdirAll(filepath.Dir(nonExec), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nonExec, []byte("plain"), 0o644); err != nil {
		t.Fatal(err)
	}
	worldWritable := filepath.Join(dir, "ww", "sagittarius")
	if err := os.MkdirAll(filepath.Dir(worldWritable), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(worldWritable, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(worldWritable, 0o777); err != nil {
		t.Fatal(err)
	}
	symlinkBin := filepath.Join(dir, "sym", "sagittarius")
	if err := os.MkdirAll(filepath.Dir(symlinkBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(goodBin, symlinkBin); err != nil {
		t.Fatal(err)
	}
	appBundleBin := filepath.Join(dir, "Sagittarius.app", "Contents", "Helpers", "sagittarius")
	if err := os.MkdirAll(filepath.Dir(appBundleBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appBundleBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		path    string
		wantOK  bool
		wantErr error
	}{
		{name: "valid regular executable", path: goodBin, wantOK: true},
		{name: "empty", path: ""},
		{name: "relative", path: "sagittarius"},
		{name: "control char", path: goodBin + "\n"},
		{name: "wrong basename", path: wrongName},
		{name: "not executable", path: nonExec},
		{name: "world writable", path: worldWritable},
		{name: "symlink", path: symlinkBin},
		{name: "directory", path: dir},
		{name: "macOS app bundle", path: appBundleBin, wantErr: ErrAppBundleTarget},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateSudoTarget(tc.path)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("ValidateSudoTarget(%q) err = %v, want nil", tc.path, err)
				}
				if got != goodBin {
					t.Fatalf("ValidateSudoTarget = %q, want %q", got, goodBin)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateSudoTarget(%q) succeeded (%q), want error", tc.path, got)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateSudoTarget(%q) err = %v, want %v", tc.path, err, tc.wantErr)
			}
		})
	}
}
