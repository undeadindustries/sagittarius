package fsservice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	binarySniffBytes = 8192
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// Backend serves workspace-confined filesystem operations for one workspace root.
type Backend interface {
	List(ctx context.Context, in protocol.FSListParams) (*protocol.FSListResult, error)
	Stat(ctx context.Context, in protocol.FSStatParams) (*protocol.FSStatResult, error)
	StatBatch(ctx context.Context, in protocol.FSStatBatchParams) (*protocol.FSStatBatchResult, error)
	Read(ctx context.Context, in protocol.FSReadParams) (*protocol.FSReadResult, error)
	Index(ctx context.Context) (*protocol.FSIndexResult, error)
	GitStatus(ctx context.Context) (*protocol.FSGitStatusResult, error)
	GitDiff(ctx context.Context, relPath string, staged bool) (*protocol.FSGitDiffResult, error)
	GitBranches(ctx context.Context) (*protocol.FSGitBranchesResult, error)
	GitCheckout(ctx context.Context, in protocol.FSGitCheckoutParams) (*protocol.FSGitCheckoutResult, error)
	Create(ctx context.Context, in protocol.FSCreateParams) (*protocol.FSCreateResult, error)
	Write(ctx context.Context, in protocol.FSWriteParams) (*protocol.FSWriteResult, error)
	BeginUpload(ctx context.Context, in protocol.FSWriteBeginParams) (UploadSession, error)
	Rename(ctx context.Context, in protocol.FSRenameParams) (*protocol.FSRenameResult, error)
	Copy(ctx context.Context, in protocol.FSCopyParams) (*protocol.FSCopyResult, error)
	Trash(ctx context.Context, in protocol.FSTrashParams) (*protocol.FSTrashResult, error)
	Restore(ctx context.Context, in protocol.FSRestoreParams) (*protocol.FSRestoreResult, error)
	TrashList(ctx context.Context) (*protocol.FSTrashListResult, error)
	TrashPurge(ctx context.Context, in protocol.FSTrashPurgeParams) (*protocol.FSTrashPurgeResult, error)
	SweepTrash(ctx context.Context, retention time.Duration, maxBytes int64) error
	Close() error
}

// DefaultWalkSkipDirs lists directories skipped when fs/index falls back from
// git ls-files to a directory walk.
var DefaultWalkSkipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	".venv":        true,
	"__pycache__":  true,
	"target":       true,
}

var windowsReservedNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"com\u00b9": true, "com\u00b2": true, "com\u00b3": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
	"lpt\u00b9": true, "lpt\u00b2": true, "lpt\u00b3": true,
}

// CleanRelPath validates and normalizes a client-supplied wire path into a
// canonical root-relative forward-slash path ("" for the workspace root when
// allowRoot is true). Escapes, absolute paths, and protected internal paths
// return typed JSON-RPC errors.
func CleanRelPath(raw string, allowRoot bool, windowsHost bool) (string, error) {
	return CleanRelPathFor(raw, allowRoot, windowsHost, tools.SagittariusDirName)
}

// CleanRelPathFor validates and normalizes raw like CleanRelPath while also
// guarding internal trash/snapshots paths under projectDir (in addition to
// ".sagittarius").
func CleanRelPathFor(raw string, allowRoot bool, windowsHost bool, projectDir string) (string, error) {
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if b < 0x20 || b == 0x7f {
			return "", rpcErr(jsonrpc.ErrInvalidParams, "path contains control characters")
		}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "." {
		if allowRoot {
			return "", nil
		}
		return "", rpcErr(jsonrpc.ErrInvalidParams, "path is required")
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "\\") || strings.HasPrefix(trimmed, "~") {
		return "", rpcErr(protocol.ErrCodePermissionDenied, "path must be workspace-relative")
	}
	if len(trimmed) >= 2 && isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
		return "", rpcErr(protocol.ErrCodePermissionDenied, "drive-qualified paths are not allowed")
	}
	// Treat backslash as a component separator so `..\escape` cannot smuggle a
	// parent traversal on either Windows or POSIX hosts.
	normalized := strings.ReplaceAll(trimmed, "\\", "/")
	parts := strings.Split(normalized, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", rpcErr(protocol.ErrCodePermissionDenied, "path escapes workspace root")
		}
		if windowsHost {
			if err := validateWindowsSegment(seg); err != nil {
				return "", err
			}
		}
		cleanParts = append(cleanParts, seg)
	}
	if len(cleanParts) == 0 {
		if allowRoot {
			return "", nil
		}
		return "", rpcErr(jsonrpc.ErrInvalidParams, "path is required")
	}
	rel := strings.Join(cleanParts, "/")
	if IsProtectedInternalRelFor(rel, projectDir) {
		return "", rpcErr(protocol.ErrCodeFSProtected, "access to internal Sagittarius metadata is not allowed")
	}
	return rel, nil
}

func validateWindowsSegment(seg string) error {
	if strings.ContainsRune(seg, ':') {
		return rpcErr(jsonrpc.ErrInvalidParams, "Windows alternate data streams are not allowed")
	}
	if strings.ContainsAny(seg, `<>:"|?*`) {
		return rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("invalid Windows filename %q", seg))
	}
	trimmed := strings.TrimRight(seg, ". ")
	if trimmed == "" {
		return rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("invalid Windows filename %q", seg))
	}
	base := trimmed
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	if windowsReservedNames[strings.ToLower(base)] {
		return rpcErr(jsonrpc.ErrInvalidParams, fmt.Sprintf("reserved Windows device name %q", seg))
	}
	return nil
}

func normalizeProjectDir(projectDir string) string {
	dir := strings.TrimSpace(projectDir)
	if dir == "" || dir == "." || dir == ".." || strings.ContainsAny(dir, `/\:`) {
		return tools.SagittariusDirName
	}
	return dir
}

func matchesProtectedProjectDir(foldedSeg, projectDir string) bool {
	if foldedSeg == tools.SagittariusDirName {
		return true
	}
	return foldedSeg == foldGuardSegment(normalizeProjectDir(projectDir))
}

func cleanMutableRelFor(raw string, windowsHost bool, root, projectDir string) (string, error) {
	rel, err := CleanRelPathFor(raw, false, windowsHost, projectDir)
	if err != nil {
		return "", err
	}
	if IsProtectedMutationRelFor(rel, projectDir) {
		return "", rpcErr(protocol.ErrCodeFSProtected, fmt.Sprintf("%s is a protected path and cannot be modified", rel))
	}
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if tools.IsProtectedEditPathFor(root, abs, projectDir, nil) {
		return "", rpcErr(protocol.ErrCodeFSProtected, fmt.Sprintf("%s is a protected path and cannot be modified", rel))
	}
	return rel, nil
}

// IsProtectedInternalRel reports whether rel addresses Sagittarius-private
// in-workspace directories (.sagittarius/trash or .sagittarius/snapshots) or
// atomic write temp artifacts (.sag-tmp-*).
func IsProtectedInternalRel(rel string) bool {
	return IsProtectedInternalRelFor(rel, tools.SagittariusDirName)
}

// IsProtectedInternalRelFor reports whether rel addresses Sagittarius-private
// in-workspace directories (<projectDir>/trash, <projectDir>/snapshots,
// .sagittarius/trash, or .sagittarius/snapshots) or atomic write temp
// artifacts (.sag-tmp-*).
func IsProtectedInternalRelFor(rel, projectDir string) bool {
	if rel == "" {
		return false
	}
	segs := strings.Split(strings.ReplaceAll(rel, "\\", "/"), "/")
	for i, seg := range segs {
		folded := foldGuardSegment(seg)
		if strings.HasPrefix(folded, ".sag-tmp-") {
			return true
		}
		if i == 0 && matchesProtectedProjectDir(folded, projectDir) && len(segs) >= 2 {
			second := foldGuardSegment(segs[1])
			if second == "trash" || second == "snapshots" {
				return true
			}
		}
	}
	return false
}

// IsProtectedMutationRel reports whether rel targets a protected Sagittarius
// internal directory or the workspace's .git repository metadata directory.
func IsProtectedMutationRel(rel string) bool {
	return IsProtectedMutationRelFor(rel, tools.SagittariusDirName)
}

// IsProtectedMutationRelFor reports whether rel targets a protected Sagittarius
// internal directory (for either projectDir or ".sagittarius") or the
// workspace's .git repository metadata directory.
func IsProtectedMutationRelFor(rel, projectDir string) bool {
	if IsProtectedInternalRelFor(rel, projectDir) {
		return true
	}
	if rel == "" {
		return true
	}
	first := rel
	if idx := strings.IndexByte(rel, '/'); idx >= 0 {
		first = rel[:idx]
	}
	return foldGuardSegment(first) == ".git"
}

// isCrossDeviceErr reports whether err indicates an EXDEV cross-filesystem rename failure.
func isCrossDeviceErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EXDEV) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "cross-device") || strings.Contains(lower, "exdev") || strings.Contains(lower, "different disk drive")
}

// ShouldSkipListingEntry reports whether an entry named name inside parentRel
// should be omitted from directory listings and walks.
func ShouldSkipListingEntry(parentRel, name string) bool {
	return ShouldSkipListingEntryFor(parentRel, name, tools.SagittariusDirName)
}

// ShouldSkipListingEntryFor reports whether an entry named name inside
// parentRel should be omitted from directory listings and walks, hiding both
// <projectDir>/{trash,snapshots} and .sagittarius/{trash,snapshots}.
func ShouldSkipListingEntryFor(parentRel, name, projectDir string) bool {
	folded := foldGuardSegment(name)
	if strings.HasPrefix(folded, ".sag-tmp-") {
		return true
	}
	if matchesProtectedProjectDir(foldGuardSegment(parentRel), projectDir) && (folded == "trash" || folded == "snapshots") {
		return true
	}
	return false
}

func foldGuardSegment(seg string) string {
	if idx := strings.IndexByte(seg, ':'); idx >= 0 {
		seg = seg[:idx]
	}
	if trimmed := strings.TrimRight(seg, ". "); trimmed != "" {
		seg = trimmed
	}
	return strings.ToLower(seg)
}

// EntryIsEffectiveDir reports whether e sorts in the directories-first bucket
// (either a directory or a symlink targeting an in-workspace directory).
func EntryIsEffectiveDir(e protocol.FSEntry) bool {
	return e.Kind == "dir" || (e.Kind == "symlink" && e.Target == "dir")
}

// CompareFSEntries orders directories (and symlinks to directories) before
// files, then applies natural case-insensitive ordering with an exact byte
// tie-breaker for determinism.
func CompareFSEntries(a, b protocol.FSEntry) int {
	ad := EntryIsEffectiveDir(a)
	bd := EntryIsEffectiveDir(b)
	if ad != bd {
		if ad {
			return -1
		}
		return 1
	}
	if a.Name == b.Name {
		return 0
	}
	if NaturalLessFold(a.Name, b.Name) {
		return -1
	}
	return 1
}

// NaturalLessFold compares strings case-insensitively while comparing embedded
// decimal digit runs numerically (so "file2.go" sorts before "file10.go").
func NaturalLessFold(a, b string) bool {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		ra, wa := utf8.DecodeRuneInString(a[ia:])
		rb, wb := utf8.DecodeRuneInString(b[ib:])
		if isASCIIDigit(ra) && isASCIIDigit(rb) {
			endA := ia
			for endA < len(a) && isASCIIDigit(rune(a[endA])) {
				endA++
			}
			endB := ib
			for endB < len(b) && isASCIIDigit(rune(b[endB])) {
				endB++
			}
			cmp := compareDecimalRuns(a[ia:endA], b[ib:endB])
			if cmp != 0 {
				return cmp < 0
			}
			ia, ib = endA, endB
			continue
		}
		la := unicode.ToLower(ra)
		lb := unicode.ToLower(rb)
		if la != lb {
			return la < lb
		}
		ia += wa
		ib += wb
	}
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

func compareDecimalRuns(a, b string) int {
	ta := strings.TrimLeft(a, "0")
	tb := strings.TrimLeft(b, "0")
	if len(ta) != len(tb) {
		if len(ta) < len(tb) {
			return -1
		}
		return 1
	}
	if ta != tb {
		if ta < tb {
			return -1
		}
		return 1
	}
	// Same numeric value: fewer leading zeros sorts first ("02" < "002").
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return 0
}

// DecodedChunk holds the classified content of a bounded file read.
type DecodedChunk struct {
	Text     string
	Data     []byte
	Encoding string
	EOL      string
	BOM      bool
	Binary   bool
}

// DecodeReadChunk classifies raw bytes read at offset into UTF-8 text (with
// leading BOM stripped and EOL detected), non-UTF-8 text bytes, or binary data.
func DecodeReadChunk(buf []byte, offset int64, truncated bool) DecodedChunk {
	if len(buf) == 0 {
		return DecodedChunk{Encoding: "utf-8"}
	}
	sniff := buf
	if len(sniff) > binarySniffBytes {
		sniff = sniff[:binarySniffBytes]
	}
	if bytes.IndexByte(sniff, 0) >= 0 {
		return DecodedChunk{
			Data:     buf,
			Encoding: "binary",
			Binary:   true,
		}
	}
	body := buf
	hasBOM := false
	if offset == 0 && bytes.HasPrefix(body, utf8BOM) {
		hasBOM = true
		body = body[len(utf8BOM):]
	}
	if truncated {
		body = trimIncompleteTrailingUTF8(body)
	}
	if !utf8.Valid(body) {
		return DecodedChunk{
			Data:     buf,
			Encoding: "non-utf8",
		}
	}
	return DecodedChunk{
		Text:     string(body),
		Encoding: "utf-8",
		EOL:      detectEOL(body),
		BOM:      hasBOM,
	}
}

func trimIncompleteTrailingUTF8(b []byte) []byte {
	// Walk back at most 3 continuation bytes (10xxxxxx) to check whether the
	// trailing rune was cut mid-sequence by the chunk boundary.
	for back := 1; back <= 3 && back <= len(b); back++ {
		idx := len(b) - back
		c := b[idx]
		if c < utf8.RuneSelf {
			return b
		}
		if utf8.RuneStart(c) {
			if utf8.FullRune(b[idx:]) {
				return b
			}
			return b[:idx]
		}
	}
	return b
}

func detectEOL(b []byte) string {
	var crlf, bareLF int
	for i := 0; i < len(b); i++ {
		if b[i] == '\n' {
			if i > 0 && b[i-1] == '\r' {
				crlf++
			} else {
				bareLF++
			}
		}
	}
	switch {
	case crlf > 0 && bareLF == 0:
		return "crlf"
	case bareLF > 0 && crlf == 0:
		return "lf"
	case crlf > 0 && bareLF > 0:
		return "mixed"
	default:
		return ""
	}
}

// ParseGitStatusPorcelainV2 parses NUL-delimited output from
// `git status --porcelain=v2 -z --branch --ignored=matching -unormal`.
func ParseGitStatusPorcelainV2(data []byte, truncated bool) protocol.FSGitStatusResult {
	return ParseGitStatusPorcelainV2For(data, truncated, tools.SagittariusDirName)
}

// ParseGitStatusPorcelainV2For parses git status porcelain v2 output while
// filtering internal trash/snapshots entries under both projectDir and
// ".sagittarius".
func ParseGitStatusPorcelainV2For(data []byte, truncated bool, projectDir string) protocol.FSGitStatusResult {
	res := protocol.FSGitStatusResult{
		IsRepo:    true,
		Truncated: truncated,
	}
	tokens := bytes.Split(data, []byte{0})
	for i := 0; i < len(tokens); i++ {
		tok := string(tokens[i])
		if tok == "" {
			continue
		}
		switch {
		case strings.HasPrefix(tok, "# branch.head "):
			head := strings.TrimSpace(strings.TrimPrefix(tok, "# branch.head "))
			if head == "(detached)" {
				res.Branch = "HEAD"
			} else {
				res.Branch = head
			}
		case strings.HasPrefix(tok, "1 "):
			// 1 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <path>
			if xy, p, ok := splitPorcelainFields(tok, 8); ok && !IsProtectedInternalRelFor(p, projectDir) {
				res.Entries = append(res.Entries, protocol.FSGitStatusEntry{Path: p, XY: xy})
			}
		case strings.HasPrefix(tok, "2 "):
			// 2 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <Xscore> <path>\0<origPath>\0
			if xy, p, ok := splitPorcelainFields(tok, 9); ok && !IsProtectedInternalRelFor(p, projectDir) {
				res.Entries = append(res.Entries, protocol.FSGitStatusEntry{Path: p, XY: xy})
			}
			if i+1 < len(tokens) {
				i++ // skip <origPath>
			}
		case strings.HasPrefix(tok, "u "):
			// u <XY> <sub> <m1> <m2> <m3> <mW> <h1> <h2> <h3> <path>
			if xy, p, ok := splitPorcelainFields(tok, 10); ok && !IsProtectedInternalRelFor(p, projectDir) {
				res.Entries = append(res.Entries, protocol.FSGitStatusEntry{Path: p, XY: xy})
			}
		case strings.HasPrefix(tok, "? "):
			p := cleanGitRel(tok[2:])
			if p != "" && !IsProtectedInternalRelFor(p, projectDir) {
				res.Entries = append(res.Entries, protocol.FSGitStatusEntry{Path: p, XY: "??"})
			}
		case strings.HasPrefix(tok, "! "):
			p := cleanGitRel(tok[2:])
			if p != "" && !IsProtectedInternalRelFor(p, projectDir) {
				res.Entries = append(res.Entries, protocol.FSGitStatusEntry{Path: p, Ignored: true})
			}
		}
	}
	return res
}

func splitPorcelainFields(rec string, spaceCount int) (xy, cleanPath string, ok bool) {
	pos := 0
	var secondField string
	for fieldIdx := 0; fieldIdx < spaceCount; fieldIdx++ {
		sp := strings.IndexByte(rec[pos:], ' ')
		if sp < 0 {
			return "", "", false
		}
		if fieldIdx == 1 {
			secondField = rec[pos : pos+sp]
		}
		pos += sp + 1
	}
	p := cleanGitRel(rec[pos:])
	if p == "" {
		return "", "", false
	}
	return secondField, p, true
}

func cleanGitRel(p string) string {
	p = strings.TrimSuffix(filepath.ToSlash(strings.TrimSpace(p)), "/")
	if p == "." {
		return ""
	}
	return p
}

func normalizeListPaging(offset, limit int) (int, int) {
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 || limit > protocol.MaxFSListEntries {
		limit = protocol.MaxFSListEntries
	}
	return offset, limit
}

func normalizeReadLength(length int) int {
	if length <= 0 || length > protocol.MaxFSReadChunkBytes {
		return protocol.MaxFSReadChunkBytes
	}
	return length
}

func mapFSError(op, rel string, err error) error {
	if err == nil {
		return nil
	}
	if rpc, ok := errors.AsType[*jsonrpc.RPCError](err); ok {
		return rpc
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return rpcErr(jsonrpc.ErrInternal, fmt.Sprintf("%s %s: %v", op, rel, err))
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "escapes from parent") || strings.Contains(lower, "outside the trusted workspace") || strings.Contains(lower, "resolves outside the trusted workspace"):
		return rpcErr(protocol.ErrCodePermissionDenied, fmt.Sprintf("%s %s: path escapes workspace root", op, rel))
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return rpcErrWithKind(jsonrpc.ErrInvalidParams, "not_exist", fmt.Sprintf("%s %s: file does not exist", op, rel))
	case errors.Is(err, fs.ErrPermission):
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: fmt.Sprintf("%s %s: permission denied", op, rel),
			Data: protocol.PermissionErrorData{
				Kind: "permission",
				Path: rel,
			},
		}
	case errors.Is(err, fs.ErrExist):
		return rpcErrWithKind(protocol.ErrCodeFSConflict, "exist", fmt.Sprintf("%s %s: already exists", op, rel))
	default:
		return rpcErr(jsonrpc.ErrInternal, fmt.Sprintf("%s %s: %v", op, rel, err))
	}
}

func rpcErr(code int, msg string) *jsonrpc.RPCError {
	return &jsonrpc.RPCError{Code: code, Message: msg}
}

func rpcErrWithKind(code int, kind, msg string) *jsonrpc.RPCError {
	return &jsonrpc.RPCError{
		Code:    code,
		Message: msg,
		Data:    map[string]string{"kind": kind},
	}
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

// cappedBuffer captures at most limit bytes written to it while allowing the
// child process to finish writing without broken-pipe errors, reporting whether
// output exceeded limit.
type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	rem := c.limit - c.buf.Len()
	if rem <= 0 {
		c.truncated = true
		return origLen, nil
	}
	if len(p) > rem {
		_, _ = c.buf.Write(p[:rem])
		c.truncated = true
		return origLen, nil
	}
	_, _ = c.buf.Write(p)
	return origLen, nil
}
