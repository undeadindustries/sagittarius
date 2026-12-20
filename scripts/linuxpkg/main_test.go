package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDebianVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		raw, want string
		wantErr   bool
	}{
		{raw: "v0.29.7", want: "0.29.7"},
		{raw: "v2.0.0", want: "2.0.0"},
		{raw: "v2.0.0-rc.1", want: "2.0.0~rc.1"},
		{raw: "2.0.0-beta.2", want: "2.0.0~beta.2"},
		{raw: "2.0.0-alpha.1", want: "2.0.0~alpha.1"},
		{raw: "v0.30.0-dev", want: "0.30.0~dev"},
		{raw: "v2.0.0-rc.1-5-gabcdef", want: "2.0.0~rc.1+5+gabcdef"},
		{raw: "v0.29.7-218-g1993c10", want: "0.29.7+218+g1993c10"},
		{raw: "0.30.0-12-gabc1234-dirty", want: "0.30.0+12+gabc1234+dirty"},
		{raw: "0.29.7-SNAPSHOT-1993c10", want: "0.29.7+SNAPSHOT+1993c10"},
		{raw: "v0.29.7-dirty", want: "0.29.7+dirty"},
		{raw: "dev", want: "0.0.0~dev"},
		{raw: "", wantErr: true},
		{raw: "1.0/evil", wantErr: true},
		{raw: "1.0 beta", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			got, err := debianVersion(tc.raw)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("debianVersion(%q) = %q, %v; want %q, err=%v", tc.raw, got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestSourceDate(t *testing.T) {
	t.Parallel()
	if got, err := sourceDate(""); err != nil || got.Unix() != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	if got, err := sourceDate("1700000000"); err != nil || got.Unix() != 1700000000 {
		t.Fatalf("set: %v %v", got, err)
	}
	if _, err := sourceDate("-1"); err == nil {
		t.Fatal("negative accepted")
	}
}

// fixture writes stub inputs and returns options pointing at them.
func fixture(t *testing.T) options {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	icons := filepath.Join(dir, "icons")
	if err := os.Mkdir(icons, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, s := range iconSizes {
		if err := os.WriteFile(filepath.Join(icons, strconv.Itoa(s)+".png"), []byte("png"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return options{
		cli:         write("sagittarius", "cli-bytes"),
		desktop:     write("sagittarius-desktop", "gui-bytes-odd"),
		desktopFile: write("app.desktop", "[Desktop Entry]\n"),
		iconDir:     icons,
		version:     "v1.2.3",
		arch:        "amd64",
		outDir:      filepath.Join(dir, "out"),
		mtime:       time.Unix(1700000000, 0).UTC(),
	}
}

func TestRunProducesDeterministicArtifacts(t *testing.T) {
	t.Parallel()

	o := fixture(t)
	if err := run(o); err != nil {
		t.Fatalf("run: %v", err)
	}
	deb1, err := os.ReadFile(filepath.Join(o.outDir, "sagittarius_1.2.3_amd64.deb"))
	if err != nil {
		t.Fatal(err)
	}
	tgz1, err := os.ReadFile(filepath.Join(o.outDir, "sagittarius-desktop-1.2.3-linux-amd64.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if err := run(o); err != nil {
		t.Fatalf("second run: %v", err)
	}
	deb2, _ := os.ReadFile(filepath.Join(o.outDir, "sagittarius_1.2.3_amd64.deb"))
	tgz2, _ := os.ReadFile(filepath.Join(o.outDir, "sagittarius-desktop-1.2.3-linux-amd64.tar.gz"))
	if !bytes.Equal(deb1, deb2) || !bytes.Equal(tgz1, tgz2) {
		t.Fatal("artifacts are not byte-identical across runs")
	}

	members := parseAr(t, deb1)
	if got := strings.Join(memberNames(members), ","); got != "debian-binary,control.tar.gz,data.tar.gz" {
		t.Fatalf("ar members = %s", got)
	}
	if string(members[0].data) != debBinaryVersion {
		t.Fatalf("debian-binary = %q", members[0].data)
	}
	control := tarFiles(t, members[1].data)
	if !strings.Contains(control["./control"].body, "Depends: "+debDepends) {
		t.Fatalf("control missing Depends:\n%s", control["./control"].body)
	}
	if !strings.Contains(control["./md5sums"].body, "  usr/bin/sagittarius\n") {
		t.Fatalf("md5sums:\n%s", control["./md5sums"].body)
	}
	data := tarFiles(t, members[2].data)
	bin := data["./usr/bin/sagittarius-desktop"]
	if bin.body != "gui-bytes-odd" || bin.mode != modeExec {
		t.Fatalf("desktop binary entry = %+v", bin)
	}
	if _, ok := data["./usr/share/icons/hicolor/512x512/apps/"+desktopAppID+".png"]; !ok {
		t.Fatal("512px icon missing from data.tar.gz")
	}
	if _, ok := data["./usr/share/applications/"+desktopAppID+".desktop"]; !ok {
		t.Fatal(".desktop missing from data.tar.gz")
	}
	if d, ok := data["./usr/"]; !ok || d.uid != 0 || !d.mtime.Equal(o.mtime) {
		t.Fatalf("usr dir entry = %+v", d)
	}

	tgz := tarFiles(t, tgz1)
	if _, ok := tgz["sagittarius-desktop-1.2.3-linux-amd64/bin/sagittarius"]; !ok {
		t.Fatalf("tar.gz missing bin/sagittarius: %v", keys(tgz))
	}
}

func TestRunRejectsBadInputs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*options)
	}{
		{"bad arch", func(o *options) { o.arch = "386" }},
		{"no version", func(o *options) { o.version = "" }},
		{"no icons", func(o *options) { o.iconDir = "" }},
		{"missing cli", func(o *options) { o.cli = filepath.Join(o.outDir, "nope") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := fixture(t)
			tc.mutate(&o)
			if err := run(o); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

type arMember struct {
	name string
	data []byte
}

func parseAr(t *testing.T, raw []byte) []arMember {
	t.Helper()
	if !bytes.HasPrefix(raw, []byte("!<arch>\n")) {
		t.Fatal("missing ar magic")
	}
	raw = raw[8:]
	var out []arMember
	for len(raw) > 0 {
		if len(raw) < 60 || string(raw[58:60]) != "`\n" {
			t.Fatalf("bad ar header %q", raw[:min(len(raw), 60)])
		}
		size, err := strconv.Atoi(strings.TrimSpace(string(raw[48:58])))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, arMember{name: strings.TrimSpace(string(raw[:16])), data: raw[60 : 60+size]})
		raw = raw[60+size+size%2:]
	}
	return out
}

func memberNames(ms []arMember) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.name
	}
	return out
}

type tarEntry struct {
	body  string
	mode  int64
	uid   int
	mtime time.Time
}

func tarFiles(t *testing.T, raw []byte) map[string]tarEntry {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]tarEntry{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[hdr.Name] = tarEntry{body: string(body), mode: hdr.Mode, uid: hdr.Uid, mtime: hdr.ModTime}
	}
}

func keys(m map[string]tarEntry) string {
	var b strings.Builder
	for k := range m {
		fmt.Fprintln(&b, k)
	}
	return b.String()
}
