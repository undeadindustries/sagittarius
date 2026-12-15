// Command linuxpkg builds the Linux desktop release artifacts: a Debian .deb
// and a relocatable .tar.gz, both carrying the CLI, the desktop app, the
// freedesktop .desktop entry, and hicolor icons.
//
// It is a pure-Go, deterministic packager so releases do not depend on
// dpkg-deb, fpm, or nfpm being installed (or on a new module), and so two
// builds of the same inputs produce byte-identical archives: every timestamp
// comes from SOURCE_DATE_EPOCH and every owner is root.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5" //nolint:gosec // dpkg's md5sums file format mandates MD5; it is an integrity list, not a security control
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	packageName  = "sagittarius"
	desktopAppID = "com.undeadindustries.sagittarius"
	maintainer   = "Undead Industries <rob@undeadindustries.com>"
	homepage     = "https://github.com/undeadindustries/sagittarius"
	debDepends   = "libgtk-4-1, libwebkitgtk-6.0-4"
	debRecommend = "openssh-client, ripgrep, git"

	modeExec = 0o755
	modeFile = 0o644
	modeDir  = 0o755

	// arFileMode is the octal mode ar records for each deb member.
	arFileMode = "100644"
	// debBinaryVersion is the deb format version member content.
	debBinaryVersion = "2.0\n"
	bytesPerKiB      = 1024
	outputDirMode    = 0o755
	outputFileMode   = 0o644
	sourceDateEnv    = "SOURCE_DATE_EPOCH"
)

// iconSizes are the hicolor sizes shipped; genicon renders each as <N>.png.
var iconSizes = []int{64, 128, 256, 512}

// supportedArches maps Go GOARCH to Debian architecture names. They happen to
// match for the two architectures we ship.
var supportedArches = map[string]string{"amd64": "amd64", "arm64": "arm64"}

// file is one payload entry, addressed by its path under the install prefix
// (for example "bin/sagittarius").
type file struct {
	rel  string
	mode int64
	data []byte
}

type options struct {
	cli, desktop, desktopFile, iconDir string
	version, arch, outDir              string
	mtime                              time.Time
}

func main() {
	var o options
	flag.StringVar(&o.cli, "cli", "", "path to the linux sagittarius binary")
	flag.StringVar(&o.desktop, "desktop", "", "path to the linux sagittarius-desktop binary")
	flag.StringVar(&o.desktopFile, "desktop-file", "", "path to the .desktop entry")
	flag.StringVar(&o.iconDir, "icons", "", "directory holding <size>.png icons")
	flag.StringVar(&o.version, "version", "", "release version (v-prefix allowed)")
	flag.StringVar(&o.arch, "arch", "", "GOARCH: amd64 or arm64")
	flag.StringVar(&o.outDir, "out", "dist", "output directory")
	flag.Parse()

	mtime, err := sourceDate(os.Getenv(sourceDateEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "linuxpkg:", err)
		os.Exit(2)
	}
	o.mtime = mtime
	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, "linuxpkg:", err)
		os.Exit(1)
	}
}

// sourceDate honours the reproducible-builds SOURCE_DATE_EPOCH convention and
// falls back to the Unix epoch so output never depends on wall-clock time.
func sourceDate(raw string) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Unix(0, 0).UTC(), nil
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || secs < 0 {
		return time.Time{}, fmt.Errorf("%s=%q: want a non-negative integer", sourceDateEnv, raw)
	}
	return time.Unix(secs, 0).UTC(), nil
}

func run(o options) error {
	debArch, ok := supportedArches[o.arch]
	if !ok {
		return fmt.Errorf("unsupported -arch %q (want amd64 or arm64)", o.arch)
	}
	debVer, err := debianVersion(o.version)
	if err != nil {
		return err
	}
	files, err := collect(o)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(o.outDir, outputDirMode); err != nil {
		return fmt.Errorf("create %s: %w", o.outDir, err)
	}

	deb, err := buildDeb(files, debVer, debArch, o.mtime)
	if err != nil {
		return err
	}
	debName := fmt.Sprintf("%s_%s_%s.deb", packageName, debVer, debArch)
	if err := os.WriteFile(filepath.Join(o.outDir, debName), deb, outputFileMode); err != nil {
		return fmt.Errorf("write %s: %w", debName, err)
	}

	tarVer := strings.TrimPrefix(o.version, "v")
	root := fmt.Sprintf("%s-desktop-%s-linux-%s", packageName, tarVer, o.arch)
	tgz, err := buildTarGz(files, root+"/", o.mtime)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(o.outDir, root+".tar.gz"), tgz, outputFileMode); err != nil {
		return fmt.Errorf("write %s.tar.gz: %w", root, err)
	}
	return nil
}

// debianVersion turns a git-describe or SemVer version into a valid Debian
// upstream version. SemVer pre-release tags (such as v2.0.0-rc.1) map the
// leading pre-release "-" to "~" so dpkg sorts them before the final release,
// while post-release git-describe snapshots (v1.2.3-4-gabc) and "-dirty" /
// "-SNAPSHOT" suffixes use "+" so they sort after the base version. Versions
// that do not start with a digit (for example "dev") are prefixed with
// "0.0.0~" so they sort before any real release.
func debianVersion(raw string) (string, error) {
	v := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if v == "" {
		return "", errors.New("-version is required")
	}
	if v[0] < '0' || v[0] > '9' {
		v = "0.0.0~" + strings.ReplaceAll(v, "-", "+")
	} else if idx := strings.IndexByte(v, '-'); idx >= 0 {
		base, rest := v[:idx], v[idx+1:]
		if !strings.Contains(base, "+") && isSemverPrereleaseSuffix(rest) {
			v = base + "~" + strings.ReplaceAll(rest, "-", "+")
		} else {
			v = strings.ReplaceAll(v, "-", "+")
		}
	}
	for _, r := range v {
		ok := r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || strings.ContainsRune(".+~", r)
		if !ok {
			return "", fmt.Errorf("version %q has character %q not allowed in a Debian version", raw, r)
		}
	}
	return v, nil
}

func isSemverPrereleaseSuffix(rest string) bool {
	first := rest
	if idx := strings.IndexByte(rest, '-'); idx >= 0 {
		first = rest[:idx]
	}
	if first == "" || strings.EqualFold(first, "dirty") || strings.EqualFold(first, "snapshot") {
		return false
	}
	for _, r := range first {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

// collect reads every payload file and assigns its prefix-relative path.
func collect(o options) ([]file, error) {
	type src struct {
		from, rel string
		mode      int64
	}
	srcs := []src{
		{o.cli, "bin/sagittarius", modeExec},
		{o.desktop, "bin/sagittarius-desktop", modeExec},
		{o.desktopFile, "share/applications/" + desktopAppID + ".desktop", modeFile},
	}
	for _, size := range iconSizes {
		srcs = append(srcs, src{
			from: filepath.Join(o.iconDir, fmt.Sprintf("%d.png", size)),
			rel:  fmt.Sprintf("share/icons/hicolor/%dx%d/apps/%s.png", size, size, desktopAppID),
			mode: modeFile,
		})
	}
	if o.iconDir == "" {
		return nil, errors.New("-icons is required")
	}
	files := make([]file, 0, len(srcs))
	for _, s := range srcs {
		if s.from == "" {
			return nil, fmt.Errorf("missing input for %s", s.rel)
		}
		data, err := os.ReadFile(s.from)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", s.from, err)
		}
		files = append(files, file{rel: s.rel, mode: s.mode, data: data})
	}
	return files, nil
}

// buildDeb assembles the ar container dpkg expects: debian-binary, then
// control.tar.gz, then data.tar.gz, in that order.
func buildDeb(files []file, version, arch string, mtime time.Time) ([]byte, error) {
	data, err := buildTarGz(prefixed(files, "usr/"), "./", mtime)
	if err != nil {
		return nil, fmt.Errorf("data.tar.gz: %w", err)
	}
	control, err := buildTarGz([]file{
		{rel: "control", mode: modeFile, data: []byte(controlFile(files, version, arch))},
		{rel: "md5sums", mode: modeFile, data: []byte(md5sums(prefixed(files, "usr/")))},
	}, "./", mtime)
	if err != nil {
		return nil, fmt.Errorf("control.tar.gz: %w", err)
	}
	var buf bytes.Buffer
	buf.WriteString("!<arch>\n")
	for _, m := range []struct {
		name string
		data []byte
	}{
		{"debian-binary", []byte(debBinaryVersion)},
		{"control.tar.gz", control},
		{"data.tar.gz", data},
	} {
		if err := writeArMember(&buf, m.name, m.data, mtime); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

func prefixed(files []file, prefix string) []file {
	out := make([]file, len(files))
	for i, f := range files {
		out[i] = file{rel: prefix + f.rel, mode: f.mode, data: f.data}
	}
	return out
}

func controlFile(files []file, version, arch string) string {
	var total int
	for _, f := range files {
		total += len(f.data)
	}
	installedKiB := (total + bytesPerKiB - 1) / bytesPerKiB
	return fmt.Sprintf(`Package: %s
Version: %s
Architecture: %s
Maintainer: %s
Installed-Size: %d
Depends: %s
Recommends: %s
Section: devel
Priority: optional
Homepage: %s
Description: Terminal and desktop AI coding agent
 Sagittarius is a multi-provider AI coding and systems agent with a terminal
 UI, a headless mode, and a GTK desktop app that share one background daemon.
`, packageName, version, arch, maintainer, installedKiB, debDepends, debRecommend, homepage)
}

func md5sums(files []file) string {
	var b strings.Builder
	for _, f := range files {
		sum := md5.Sum(f.data) //nolint:gosec // see import comment
		fmt.Fprintf(&b, "%s  %s\n", hex.EncodeToString(sum[:]), f.rel)
	}
	return b.String()
}

// writeArMember writes one BSD/SysV common-format ar header and payload,
// padding odd-length payloads to an even boundary as the format requires.
func writeArMember(w *bytes.Buffer, name string, data []byte, mtime time.Time) error {
	if len(name) > 16 {
		return fmt.Errorf("ar member name %q exceeds 16 bytes", name)
	}
	fmt.Fprintf(w, "%-16s%-12d%-6d%-6d%-8s%-10d`\n", name, mtime.Unix(), 0, 0, arFileMode, len(data))
	w.Write(data)
	if len(data)%2 == 1 {
		w.WriteByte('\n')
	}
	return nil
}

// buildTarGz writes files (plus every parent directory) under root, sorted,
// root-owned, and stamped with mtime so the archive is reproducible.
func buildTarGz(files []file, root string, mtime time.Time) ([]byte, error) {
	dirs := map[string]struct{}{}
	for _, f := range files {
		for d := path.Dir(f.rel); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = struct{}{}
		}
	}
	type entry struct {
		name string
		f    *file
	}
	entries := make([]entry, 0, len(dirs)+len(files))
	for d := range dirs {
		entries = append(entries, entry{name: d + "/"})
	}
	for i := range files {
		entries = append(entries, entry{name: files[i].rel, f: &files[i]})
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.name, b.name) })

	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, fmt.Errorf("gzip writer: %w", err)
	}
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:    root + e.name,
			ModTime: mtime,
			Uname:   "root",
			Gname:   "root",
			Format:  tar.FormatGNU,
		}
		if e.f == nil {
			hdr.Typeflag = tar.TypeDir
			hdr.Mode = modeDir
		} else {
			hdr.Typeflag = tar.TypeReg
			hdr.Mode = e.f.mode
			hdr.Size = int64(len(e.f.data))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, fmt.Errorf("tar header %s: %w", hdr.Name, err)
		}
		if e.f != nil {
			if _, err := io.Copy(tw, bytes.NewReader(e.f.data)); err != nil {
				return nil, fmt.Errorf("tar body %s: %w", hdr.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, fmt.Errorf("close tar: %w", err)
	}
	if err := gz.Close(); err != nil {
		return nil, fmt.Errorf("close gzip: %w", err)
	}
	return buf.Bytes(), nil
}
