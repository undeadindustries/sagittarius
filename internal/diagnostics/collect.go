package diagnostics

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tools/checks"
)

// Severity classifies how serious a diagnostic Finding is, driving whether it
// is surfaced to the model (error/warning) and/or the user (style included).
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityStyle   Severity = "style"
)

// Finding represents a single diagnostic issue from a tool or LSP server.
type Finding struct {
	Tool     string
	Severity Severity
	Message  string
}

// Report holds the aggregated results of a post-write check batch.
type Report struct {
	Findings     []Finding
	MissingTools []MissingTool
	// ExecutionErrors records check timeouts or subprocess launch failures that
	// prevented a check from evaluating the code (user-visible, never sent to the
	// model as code defects).
	ExecutionErrors []string
}

// MissingTool represents a tool that was required but not found or not approved.
type MissingTool struct {
	Name        string
	InstallHint string
}

// RepoLocalPolicy controls whether a toolResolver may run a binary resolved
// from inside the workspace (e.g. node_modules/.bin, .venv/bin) rather than a
// system-wide install. Repo-local binaries execute code checked into the
// repository being worked on, so this is a deliberate trust decision.
type RepoLocalPolicy string

const (
	// RepoLocalPrompt asks ApproveRepoLocal once per tool command per Collect
	// run. Without an ApproveRepoLocal callback (e.g. headless runs) it
	// denies automatically rather than prompting.
	RepoLocalPrompt RepoLocalPolicy = "prompt"
	// RepoLocalAllow always runs repo-local binaries without asking.
	RepoLocalAllow RepoLocalPolicy = "allow"
	// RepoLocalDeny never runs repo-local binaries; they are skipped silently
	// (not reported as a missing tool).
	RepoLocalDeny RepoLocalPolicy = "deny"
)

// ProbeFS abstracts read-only file and PATH lookups for diagnostics collection
// so remote workspaces execute probes on the remote Host instead of inspecting
// the client machine's filesystem. tools.Host satisfies ProbeFS directly.
type ProbeFS interface {
	Stat(path string) (fs.FileInfo, error)
	ReadFile(path string) ([]byte, error)
	LookPath(env []string, name string) (string, error)
}

type osProbeFS struct{}

func (osProbeFS) Stat(path string) (fs.FileInfo, error) { return os.Stat(path) }
func (osProbeFS) ReadFile(path string) ([]byte, error)  { return os.ReadFile(path) }
func (osProbeFS) LookPath(env []string, name string) (string, error) {
	pathEnv, hasPath := lookupEnvVar(env, "PATH")
	if env == nil && !hasPath {
		pathEnv = os.Getenv("PATH")
	}
	return lookPathInPATH(pathEnv, env, name)
}

// Options configure the behavior of a diagnostics run.
type Options struct {
	Root          string
	Paths         []string // relative to Root, or absolute
	ModuleWide    bool
	SkipCrossFile bool // skip LSP, ModuleChecks, and CrossFile FileChecks (e.g. inside parallel write-leased children)
	Timeout       time.Duration
	LSP           Diagnoser // nil when unavailable

	// RepoLocalPolicy governs whether a tool binary resolved from inside Root
	// may run. Defaults to RepoLocalPrompt.
	RepoLocalPolicy RepoLocalPolicy
	// ApproveRepoLocal is consulted once per tool command when RepoLocalPolicy
	// is RepoLocalPrompt; it receives the tool's command name and its
	// resolved repo-local path. Nil denies repo-local tools without
	// prompting.
	ApproveRepoLocal func(tool, path string) bool
	// Env supplies the environment (notably PATH) used to resolve and run
	// diagnostic check commands. Nil falls back to os.Environ().
	Env []string
	// FS overrides local file and PATH probes when non-nil (for example a
	// remote tools.Host).
	FS ProbeFS
	// Runner overrides subprocess execution for file and module checks when
	// non-nil.
	Runner checks.CommandRunner
}

// Diagnoser is the interface for querying diagnostics (implemented by LSP
// clients via lsp.PoolDiagnoser). root is the language's resolved module/
// workspace root (see findRoot), used to start or reuse the correct server
// instance — it is not necessarily Options.Root.
type Diagnoser interface {
	Diagnostics(ctx context.Context, root string, absPaths []string) ([]Finding, error)
}

// Tool represents an external binary check (linter or formatter).
type Tool struct {
	Name           string
	Command        string
	Args           []string
	FailOnOutput   bool
	CrossFile      bool // true when the tool resolves cross-file imports (e.g. mypy)
	Severity       Severity
	Precondition   func(root string) bool
	PreconditionFS func(root string, fsys ProbeFS) bool
	Fallback       *Tool
	InstallHint    string
}

// ServerSpec describes an LSP server for a language.
type ServerSpec struct {
	Command        string
	Args           []string
	Precondition   func(root string) bool
	PreconditionFS func(root string, fsys ProbeFS) bool
	InstallHint    string
}

// Language defines the tooling registry entry for a file extension.
type Language struct {
	ID           string
	Extensions   []string
	RootMarkers  []string
	FileChecks   []Tool
	ModuleChecks []Tool
	Server       *ServerSpec
}

type lookPathResult struct {
	path string
	err  error
}

// toolResolver resolves check binaries on PATH for the lifetime of one
// Collect run, keying lookups by a SHA-256 hash of the active PATH and
// applying the repo-local approval policy with per-command memoization.
type toolResolver struct {
	wsRoot   string
	policy   RepoLocalPolicy
	approve  func(tool, path string) bool
	decided  map[string]bool
	env      []string
	fsys     ProbeFS
	pathHash string
	cache    map[string]lookPathResult
}

func newToolResolver(opts Options) *toolResolver {
	policy := opts.RepoLocalPolicy
	if policy == "" {
		policy = RepoLocalPrompt
	}
	fsys := opts.FS
	if fsys == nil {
		fsys = osProbeFS{}
	}
	pathEnv, hasPath := lookupEnvVar(opts.Env, "PATH")
	if opts.Env == nil && !hasPath && opts.FS == nil {
		pathEnv = os.Getenv("PATH")
	}
	sum := sha256.Sum256([]byte(pathEnv))
	return &toolResolver{
		wsRoot:   opts.Root,
		policy:   policy,
		approve:  opts.ApproveRepoLocal,
		decided:  make(map[string]bool),
		env:      opts.Env,
		fsys:     fsys,
		pathHash: hex.EncodeToString(sum[:]),
		cache:    make(map[string]lookPathResult),
	}
}

func (tr *toolResolver) lookPath(file string) (string, error) {
	key := tr.pathHash + "\x00" + file
	if res, ok := tr.cache[key]; ok {
		return res.path, res.err
	}
	path, err := tr.fsys.LookPath(tr.env, file)
	tr.cache[key] = lookPathResult{path: path, err: err}
	return path, err
}

func lookupEnvVar(env []string, key string) (string, bool) {
	prefix := key + "="
	found := false
	val := ""
	for _, entry := range env {
		if after, ok := strings.CutPrefix(entry, prefix); ok {
			val = after
			found = true
		}
	}
	return val, found
}

func lookPathInPATH(pathEnv string, env []string, file string) (string, error) {
	if file == "" {
		return "", &exec.Error{Name: file, Err: exec.ErrNotFound}
	}
	if strings.ContainsRune(file, filepath.Separator) || (runtime.GOOS == "windows" && strings.ContainsRune(file, '/')) {
		if err := isExecutableFile(file); err != nil {
			return "", &exec.Error{Name: file, Err: err}
		}
		return file, nil
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, file)
		if runtime.GOOS == "windows" {
			if found, ok := findWindowsExecutable(candidate, env); ok {
				return found, nil
			}
			continue
		}
		if isExecutableFile(candidate) == nil {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: file, Err: exec.ErrNotFound}
}

func isExecutableFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fs.ErrPermission
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return fs.ErrPermission
	}
	return nil
}

func findWindowsExecutable(candidate string, env []string) (string, bool) {
	pathExt, ok := lookupEnvVar(env, "PATHEXT")
	if !ok || pathExt == "" {
		pathExt = ".COM;.EXE;.BAT;.CMD"
	}
	if filepath.Ext(candidate) != "" && isExecutableFile(candidate) == nil {
		return candidate, true
	}
	for ext := range strings.SplitSeq(pathExt, ";") {
		if ext == "" {
			continue
		}
		withExt := candidate + ext
		if isExecutableFile(withExt) == nil {
			return withExt, true
		}
	}
	return "", false
}

// resolve checks preconditions and resolves the command on the PATH, gating
// repo-local binaries behind the configured RepoLocalPolicy.
func (tr *toolResolver) resolve(root string, t Tool) (*Tool, error) {
	if t.PreconditionFS != nil && !t.PreconditionFS(root, tr.fsys) {
		return nil, nil // Not an error, just skip silently
	}
	if t.PreconditionFS == nil && t.Precondition != nil && !t.Precondition(root) {
		return nil, nil // Not an error, just skip silently
	}

	path, err := tr.lookPath(t.Command)
	if err == nil {
		if tr.isRepoLocal(path) && !tr.approved(t.Command, path) {
			return nil, nil // policy-denied, not a missing tool
		}
		return &t, nil
	}

	if t.Fallback != nil {
		return tr.resolve(root, *t.Fallback)
	}

	return nil, err
}

// isRepoLocal reports whether resolvedPath lives inside the workspace root.
func (tr *toolResolver) isRepoLocal(resolvedPath string) bool {
	if tr.wsRoot == "" {
		return false
	}
	rel, err := filepath.Rel(tr.wsRoot, resolvedPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// approved applies the repo-local policy for command, prompting (and
// memoizing the answer) at most once per Collect run under RepoLocalPrompt.
func (tr *toolResolver) approved(command, path string) bool {
	switch tr.policy {
	case RepoLocalAllow:
		return true
	case RepoLocalDeny:
		return false
	default: // RepoLocalPrompt
		if v, ok := tr.decided[command]; ok {
			return v
		}
		if tr.approve == nil {
			return false // headless / no prompt available: deny by default
		}
		v := tr.approve(command, path)
		tr.decided[command] = v
		return v
	}
}

// exists is a helper for preconditions.
func exists(root, name string) bool {
	return existsFS(osProbeFS{}, root, name)
}

func existsFS(fsys ProbeFS, root, name string) bool {
	if fsys == nil {
		fsys = osProbeFS{}
	}
	_, err := fsys.Stat(filepath.Join(root, name))
	return err == nil
}

func fileContainsFS(fsys ProbeFS, root, name, substr string) bool {
	if fsys == nil {
		fsys = osProbeFS{}
	}
	data, err := fsys.ReadFile(filepath.Join(root, name))
	if err != nil {
		return false
	}
	return strings.Contains(string(data), substr)
}

// hasMypyConfig checks if mypy is explicitly configured in the project.
func hasMypyConfig(root string) bool {
	return hasMypyConfigFS(root, osProbeFS{})
}

func hasMypyConfigFS(root string, fsys ProbeFS) bool {
	return existsFS(fsys, root, "mypy.ini") ||
		existsFS(fsys, root, ".mypy.ini") ||
		fileContainsFS(fsys, root, "pyproject.toml", "[tool.mypy]") ||
		fileContainsFS(fsys, root, "setup.cfg", "[mypy]")
}

func anyExistsFS(names ...string) func(string, ProbeFS) bool {
	return func(root string, fsys ProbeFS) bool {
		for _, n := range names {
			if existsFS(fsys, root, n) {
				return true
			}
		}
		return false
	}
}

// Registry exposes the internal language registry for documentation or tests.
func Registry() []Language {
	return registry
}

// The registry definitions.
var registry = []Language{
	{
		ID:          "go",
		Extensions:  []string{".go"},
		RootMarkers: []string{"go.mod"},
		FileChecks: []Tool{
			{Name: "gofmt", Command: "gofmt", Args: []string{"-l"}, FailOnOutput: true, Severity: SeverityStyle, InstallHint: "included with go"},
		},
		ModuleChecks: []Tool{
			{Name: "vet", Command: "go", Args: []string{"vet", "./..."}, Severity: SeverityError, InstallHint: "install the Go toolchain from https://go.dev/dl/"},
			{Name: "build", Command: "go", Args: []string{"build", "./..."}, Severity: SeverityError, InstallHint: "install the Go toolchain from https://go.dev/dl/"},
		},
		Server: &ServerSpec{
			Command:      "gopls",
			Precondition: func(root string) bool { return exists(root, "go.mod") },
			InstallHint:  "go install golang.org/x/tools/gopls@latest",
		},
	},
	{
		ID:          "python",
		Extensions:  []string{".py"},
		RootMarkers: []string{"pyproject.toml", "requirements.txt", "setup.py", "setup.cfg"},
		FileChecks: []Tool{
			{Name: "ruff", Command: "ruff", Args: []string{"check"}, Severity: SeverityWarning, InstallHint: "pip install ruff", Fallback: &Tool{Name: "py_compile", Command: "python3", Args: []string{"-m", "py_compile"}, Severity: SeverityError, InstallHint: "install python"}},
			{Name: "ruff format", Command: "ruff", Args: []string{"format", "--check"}, Severity: SeverityStyle, InstallHint: "pip install ruff"},
			{Name: "mypy", Command: "mypy", Args: []string{}, CrossFile: true, Severity: SeverityError, Precondition: hasMypyConfig, PreconditionFS: hasMypyConfigFS, InstallHint: "pip install mypy"},
		},
		Server: &ServerSpec{
			Command:     "pyright-langserver",
			Args:        []string{"--stdio"},
			InstallHint: "npm install -g pyright",
		},
	},
	{
		ID:          "typescript",
		Extensions:  []string{".ts", ".tsx"},
		RootMarkers: []string{"package.json", "tsconfig.json"},
		FileChecks: []Tool{
			{Name: "eslint", Command: "eslint", Args: []string{}, Severity: SeverityWarning, Precondition: func(root string) bool {
				return exists(root, "eslint.config.js") || exists(root, ".eslintrc.js") || exists(root, ".eslintrc.json")
			}, PreconditionFS: anyExistsFS("eslint.config.js", ".eslintrc.js", ".eslintrc.json"), InstallHint: "npm install eslint", Fallback: &Tool{Name: "node check", Command: "node", Args: []string{"--check"}, Severity: SeverityError, InstallHint: "install nodejs"}},
			{Name: "prettier", Command: "prettier", Args: []string{"--check"}, Severity: SeverityStyle, Precondition: func(root string) bool { return exists(root, ".prettierrc") || exists(root, ".prettierrc.json") }, PreconditionFS: anyExistsFS(".prettierrc", ".prettierrc.json"), InstallHint: "npm install --save-dev prettier"},
		},
		ModuleChecks: []Tool{
			{Name: "tsc", Command: "tsc", Args: []string{"--noEmit"}, Severity: SeverityError, Precondition: func(root string) bool { return exists(root, "tsconfig.json") }, PreconditionFS: anyExistsFS("tsconfig.json"), InstallHint: "npm install --save-dev typescript"},
		},
		Server: &ServerSpec{
			Command:        "typescript-language-server",
			Args:           []string{"--stdio"},
			Precondition:   func(root string) bool { return exists(root, "package.json") || exists(root, "tsconfig.json") },
			PreconditionFS: anyExistsFS("package.json", "tsconfig.json"),
			InstallHint:    "npm install -g typescript-language-server typescript",
		},
	},
	{
		ID:          "javascript",
		Extensions:  []string{".js", ".jsx", ".mjs", ".cjs"},
		RootMarkers: []string{"package.json"},
		FileChecks: []Tool{
			{Name: "eslint", Command: "eslint", Args: []string{}, Severity: SeverityWarning, Precondition: func(root string) bool {
				return exists(root, "eslint.config.js") || exists(root, ".eslintrc.js") || exists(root, ".eslintrc.json")
			}, PreconditionFS: anyExistsFS("eslint.config.js", ".eslintrc.js", ".eslintrc.json"), InstallHint: "npm install eslint", Fallback: &Tool{Name: "node check", Command: "node", Args: []string{"--check"}, Severity: SeverityError, InstallHint: "install nodejs"}},
			{Name: "prettier", Command: "prettier", Args: []string{"--check"}, Severity: SeverityStyle, Precondition: func(root string) bool { return exists(root, ".prettierrc") || exists(root, ".prettierrc.json") }, PreconditionFS: anyExistsFS(".prettierrc", ".prettierrc.json"), InstallHint: "npm install --save-dev prettier"},
		},
		Server: &ServerSpec{
			Command:        "typescript-language-server",
			Args:           []string{"--stdio"},
			Precondition:   func(root string) bool { return exists(root, "package.json") },
			PreconditionFS: anyExistsFS("package.json"),
			InstallHint:    "npm install -g typescript-language-server typescript",
		},
	},
	{
		ID:          "rust",
		Extensions:  []string{".rs"},
		RootMarkers: []string{"Cargo.toml"},
		FileChecks: []Tool{
			{Name: "rustfmt", Command: "rustfmt", Args: []string{"--check"}, Severity: SeverityStyle, InstallHint: "included with rustup"},
		},
		ModuleChecks: []Tool{
			{Name: "clippy", Command: "cargo", Args: []string{"clippy"}, Severity: SeverityWarning, InstallHint: "install Rust via https://rustup.rs"},
		},
		Server: &ServerSpec{
			Command:      "rust-analyzer",
			Precondition: func(root string) bool { return exists(root, "Cargo.toml") },
			InstallHint:  "install rust-analyzer via rustup or package manager",
		},
	},
	{
		ID:          "c/c++",
		Extensions:  []string{".c", ".cc", ".cpp", ".cxx", ".h", ".hpp"},
		RootMarkers: []string{"compile_commands.json", "compile_flags.txt", "CMakeLists.txt", "Makefile"},
		FileChecks: []Tool{
			{Name: "clang-format", Command: "clang-format", Args: []string{"--dry-run", "-Werror"}, Severity: SeverityStyle, InstallHint: "install clang-format"},
			{Name: "clang-tidy", Command: "clang-tidy", Args: []string{}, CrossFile: true, Severity: SeverityWarning, Precondition: func(root string) bool { return exists(root, "compile_commands.json") }, PreconditionFS: anyExistsFS("compile_commands.json"), InstallHint: "install clang-tidy"},
		},
		Server: &ServerSpec{
			Command: "clangd",
			Precondition: func(root string) bool {
				return exists(root, "compile_commands.json") || exists(root, "compile_flags.txt")
			},
			InstallHint: "install clangd",
		},
	},
	{
		ID:          "java",
		Extensions:  []string{".java"},
		RootMarkers: []string{"pom.xml", "build.gradle", "build.gradle.kts"},
		FileChecks: []Tool{
			{Name: "google-java-format", Command: "google-java-format", Args: []string{"--dry-run"}, Severity: SeverityStyle, InstallHint: "install google-java-format"},
		},
		Server: &ServerSpec{
			Command: "jdtls",
			Precondition: func(root string) bool {
				return exists(root, "pom.xml") || exists(root, "build.gradle") || exists(root, "build.gradle.kts")
			},
			InstallHint: "install eclipse.jdt.ls",
		},
	},
	{
		ID:          "kotlin",
		Extensions:  []string{".kt", ".kts"},
		RootMarkers: []string{"build.gradle.kts", "build.gradle", "pom.xml"},
		FileChecks: []Tool{
			{Name: "ktlint", Command: "ktlint", Args: []string{}, Severity: SeverityStyle, InstallHint: "install ktlint"},
		},
		Server: &ServerSpec{
			Command: "kotlin-language-server",
			Precondition: func(root string) bool {
				return exists(root, "build.gradle.kts") || exists(root, "build.gradle") || exists(root, "pom.xml")
			},
			InstallHint: "install kotlin-language-server",
		},
	},
	{
		ID:          "php",
		Extensions:  []string{".php"},
		RootMarkers: []string{"composer.json"},
		FileChecks: []Tool{
			{Name: "php syntax", Command: "php", Args: []string{"-l"}, Severity: SeverityError, InstallHint: "install php"},
			{Name: "php-cs-fixer", Command: "php-cs-fixer", Args: []string{"fix", "--dry-run", "--diff"}, Severity: SeverityStyle, Precondition: func(root string) bool {
				return exists(root, ".php-cs-fixer.dist.php") || exists(root, ".php-cs-fixer.php")
			}, PreconditionFS: anyExistsFS(".php-cs-fixer.dist.php", ".php-cs-fixer.php"), InstallHint: "composer require --dev friendsofphp/php-cs-fixer"},
			{Name: "phpcs", Command: "phpcs", Args: []string{}, Severity: SeverityWarning, Precondition: func(root string) bool { return exists(root, "phpcs.xml") || exists(root, "phpcs.xml.dist") }, PreconditionFS: anyExistsFS("phpcs.xml", "phpcs.xml.dist"), InstallHint: "composer require --dev squizlabs/php_codesniffer"},
		},
		Server: &ServerSpec{
			Command:      "intelephense",
			Args:         []string{"--stdio"},
			Precondition: func(root string) bool { return exists(root, "composer.json") },
			InstallHint:  "npm install -g intelephense",
		},
	},
	{
		ID:          "csharp",
		Extensions:  []string{".cs"},
		RootMarkers: []string{".sln", ".csproj"},
		ModuleChecks: []Tool{
			{Name: "dotnet format", Command: "dotnet", Args: []string{"format", "--verify-no-changes"}, Severity: SeverityStyle, InstallHint: "install dotnet sdk"},
		},
	},
	{
		ID:          "ruby",
		Extensions:  []string{".rb"},
		RootMarkers: []string{"Gemfile"},
		FileChecks: []Tool{
			{Name: "rubocop", Command: "rubocop", Args: []string{}, Severity: SeverityWarning, Precondition: func(root string) bool { return exists(root, ".rubocop.yml") }, PreconditionFS: anyExistsFS(".rubocop.yml"), InstallHint: "gem install rubocop", Fallback: &Tool{Name: "ruby syntax", Command: "ruby", Args: []string{"-c"}, Severity: SeverityError, InstallHint: "install ruby"}},
		},
		Server: &ServerSpec{
			Command:      "solargraph",
			Args:         []string{"stdio"},
			Precondition: func(root string) bool { return exists(root, "Gemfile") },
			InstallHint:  "gem install solargraph",
		},
	},
	{
		ID:          "bash",
		Extensions:  []string{".sh", ".bash"},
		RootMarkers: []string{".git"}, // Fallback to repo root, mostly for standalone scripts
		FileChecks: []Tool{
			{Name: "shellcheck", Command: "shellcheck", Args: []string{}, Severity: SeverityWarning, InstallHint: "install shellcheck", Fallback: &Tool{Name: "bash syntax", Command: "bash", Args: []string{"-n"}, Severity: SeverityError, InstallHint: "install bash"}},
			{Name: "shfmt", Command: "shfmt", Args: []string{"-d"}, Severity: SeverityStyle, InstallHint: "install shfmt"},
		},
		Server: &ServerSpec{
			Command:     "bash-language-server",
			Args:        []string{"start"},
			InstallHint: "npm install -g bash-language-server",
		},
	},
	{
		ID:          "crontab",
		Extensions:  []string{"crontab"},
		RootMarkers: []string{".git"},
		FileChecks: []Tool{
			{Name: "crontab syntax", Command: "crontab", Args: []string{"-c"}, Severity: SeverityError, InstallHint: "install cronie or another cron package", Fallback: &Tool{Name: "crontab", Command: "crontab", Args: []string{"-l"}, Severity: SeverityError, InstallHint: "install cronie or another cron package"}},
		},
	},
	{
		ID:          "yaml",
		Extensions:  []string{".yml", ".yaml"},
		RootMarkers: []string{".git"},
		FileChecks: []Tool{
			{Name: "yamllint", Command: "yamllint", Args: []string{}, Severity: SeverityWarning, InstallHint: "pip install yamllint"},
			{Name: "ansible-lint", Command: "ansible-lint", Args: []string{}, Severity: SeverityWarning, Precondition: func(root string) bool { return exists(root, "ansible.cfg") }, PreconditionFS: anyExistsFS("ansible.cfg"), InstallHint: "pip install ansible-lint"},
		},
	},
	{
		ID:          "dockerfile",
		Extensions:  []string{".dockerfile", "Dockerfile"},
		RootMarkers: []string{".git"},
		FileChecks: []Tool{
			{Name: "hadolint", Command: "hadolint", Args: []string{}, Severity: SeverityWarning, InstallHint: "install hadolint"},
		},
	},
	{
		ID:          "systemd",
		Extensions:  []string{".service", ".timer", ".socket", ".mount", ".target"},
		RootMarkers: []string{".git"},
		FileChecks: []Tool{
			{Name: "systemd-analyze", Command: "systemd-analyze", Args: []string{"verify"}, Severity: SeverityError, InstallHint: "linux only"},
		},
	},
	{
		ID:          "json",
		Extensions:  []string{".json"},
		RootMarkers: []string{".git"},
		FileChecks: []Tool{
			{Name: "jq", Command: "jq", Args: []string{"empty"}, Severity: SeverityError, InstallHint: "install jq", Fallback: &Tool{Name: "python json.tool", Command: "python3", Args: []string{"-m", "json.tool"}, Severity: SeverityError, InstallHint: "install python"}},
		},
	},
	{
		ID:          "toml",
		Extensions:  []string{".toml"},
		RootMarkers: []string{".git"},
		FileChecks: []Tool{
			{Name: "taplo", Command: "taplo", Args: []string{"check"}, Severity: SeverityWarning, InstallHint: "install taplo", Fallback: &Tool{Name: "python json.tool", Command: "python3", Args: []string{"-m", "json.tool"}, Severity: SeverityError, InstallHint: "install python"}},
		},
	},
	{
		ID:          "terraform",
		Extensions:  []string{".tf"},
		RootMarkers: []string{".terraform"},
		FileChecks: []Tool{
			{Name: "terraform validate", Command: "terraform", Args: []string{"validate"}, CrossFile: true, Severity: SeverityError, Precondition: func(root string) bool { return exists(root, ".terraform") }, PreconditionFS: anyExistsFS(".terraform"), InstallHint: "install terraform"},
			{Name: "tflint", Command: "tflint", Args: []string{}, Severity: SeverityWarning, Precondition: func(root string) bool { return exists(root, ".tflint.hcl") }, PreconditionFS: anyExistsFS(".tflint.hcl"), InstallHint: "install tflint"},
		},
	},
}

// FindLanguage returns the registry entry matching the file extension.
func FindLanguage(path string) *Language {
	ext := filepath.Ext(path)
	if ext == "" {
		// e.g. "Dockerfile"
		ext = filepath.Base(path)
	}

	for i := range registry {
		for _, e := range registry[i].Extensions {
			if strings.EqualFold(e, ext) {
				return &registry[i]
			}
		}
	}
	return nil
}

// findRoot walks up from startDir looking for root markers.
// Stops at wsRoot if provided, or the filesystem root.
func findRoot(startDir, wsRoot string, markers []string) string {
	return findRootFS(osProbeFS{}, startDir, wsRoot, markers)
}

func findRootFS(fsys ProbeFS, startDir, wsRoot string, markers []string) string {
	if fsys == nil {
		fsys = osProbeFS{}
	}
	dir := filepath.Clean(startDir)
	if wsRoot != "" {
		wsRoot = filepath.Clean(wsRoot)
		rel, err := filepath.Rel(wsRoot, dir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return ""
		}
	}

	for {
		for _, m := range markers {
			if existsFS(fsys, dir, m) {
				return dir
			}
		}

		if dir == wsRoot {
			break
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

const maxLSPBudget = 15 * time.Second

func lspSubContext(parent context.Context, totalTimeout time.Duration) (context.Context, context.CancelFunc) {
	if totalTimeout <= 0 {
		return context.WithTimeout(parent, maxLSPBudget)
	}
	budget := min(totalTimeout/3, maxLSPBudget)
	if budget < 2*time.Second && totalTimeout >= 4*time.Second {
		budget = 2 * time.Second
	}
	if budget <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, budget)
}

// Collect runs post-write diagnostics on the given files.
func Collect(ctx context.Context, opts Options) (Report, error) {
	if len(opts.Paths) == 0 {
		return Report{}, nil
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	var r Report
	seenMissing := make(map[string]bool)
	tr := newToolResolver(opts)
	fsys := tr.fsys

	// Group files by directory and language
	type runTarget struct {
		Lang  *Language
		Root  string
		Dir   string // Where to run if no root found
		Files []string
	}
	targets := make(map[string]*runTarget)

	for _, p := range opts.Paths {
		absPath := p
		if !filepath.IsAbs(absPath) {
			absPath = filepath.Join(opts.Root, p)
		}
		absPath = filepath.Clean(absPath)
		if _, err := fsys.Stat(absPath); err != nil {
			continue
		}
		lang := FindLanguage(absPath)
		if lang == nil {
			continue
		}

		dir := filepath.Dir(absPath)
		root := findRootFS(fsys, dir, opts.Root, lang.RootMarkers)

		key := fmt.Sprintf("%s:%s", lang.ID, root)
		if root == "" {
			// No root found (e.g. out-of-workspace sysadmin write).
			// Group by the file's own directory instead, and never run module-wide checks.
			key = fmt.Sprintf("%s:dir:%s", lang.ID, dir)
		}

		if t, ok := targets[key]; ok {
			t.Files = append(t.Files, absPath)
		} else {
			targets[key] = &runTarget{
				Lang:  lang,
				Root:  root,
				Dir:   dir,
				Files: []string{absPath},
			}
		}
	}

	for _, t := range targets {
		runDir := t.Root
		if runDir == "" {
			runDir = t.Dir
		}

		// LSP diagnostics (if available) replace module checks. Cap LSP to a
		// bounded slice of the overall timeout so a wedged language server can
		// never starve fast CLI file checks like ruff or gofmt.
		lspHandled := false
		if !opts.SkipCrossFile && opts.LSP != nil && t.Lang.Server != nil && runCtx.Err() == nil {
			lspCtx, lspCancel := lspSubContext(runCtx, opts.Timeout)
			findings, err := opts.LSP.Diagnostics(lspCtx, runDir, t.Files)
			lspCancel()
			if err == nil {
				r.Findings = append(r.Findings, findings...)
				lspHandled = true
			} else {
				slog.Debug("LSP diagnostics failed", "language", t.Lang.ID, "root", runDir, "error", err)
			}
		}

		// File checks (lint, format) always run
		for _, check := range t.Lang.FileChecks {
			if opts.SkipCrossFile && check.CrossFile {
				continue
			}
			if err := runCtx.Err(); err != nil {
				r.ExecutionErrors = append(r.ExecutionErrors, fmt.Sprintf("[%s] check timed out before running (%v)", check.Name, err))
				break
			}
			tool, err := tr.resolve(runDir, check)
			if err != nil {
				if !seenMissing[check.Command] {
					seenMissing[check.Command] = true
					hint := check.InstallHint
					if hint == "" {
						hint = checks.InstallHint(check.Command)
					}
					r.MissingTools = append(r.MissingTools, MissingTool{Name: check.Command, InstallHint: hint})
				}
				continue
			}
			if tool == nil {
				continue // Precondition failed, silent skip
			}

			// We need to pass the file paths relative to the runDir
			relPaths := make([]string, 0, len(t.Files))
			for _, f := range t.Files {
				if rel, err := filepath.Rel(runDir, f); err == nil {
					relPaths = append(relPaths, rel)
				} else {
					relPaths = append(relPaths, f)
				}
			}

			// The registry stores each check's Args as pure flags with no
			// trailing default target (unlike run_project_checks's
			// checks.Check, whose Args end in a replaceable "." / "./...").
			// checks.Argv narrows a trailing target; here there is none to
			// narrow, so the file paths are simply appended.
			cc := checks.Check{
				Name:         tool.Name,
				Command:      tool.Command,
				Args:         tool.Args,
				FailOnOutput: tool.FailOnOutput,
			}
			argv := append(slices.Clone(tool.Args), relPaths...)

			ok, exitCode, output := checks.RunWith(runCtx, runDir, opts.Env, opts.Runner, cc, argv)
			if !ok {
				if exitCode == -1 && (runCtx.Err() != nil || isExecutionTimeoutOutput(output)) {
					r.ExecutionErrors = append(r.ExecutionErrors, fmt.Sprintf("[%s] %s", tool.Name, output))
					continue
				}
				r.Findings = append(r.Findings, Finding{
					Tool:     tool.Name,
					Severity: tool.Severity,
					Message:  output,
				})
			}
		}

		// Module checks (vet, build) run if enabled and not subsumed by LSP
		if !opts.SkipCrossFile && opts.ModuleWide && !lspHandled && t.Root != "" {
			for _, check := range t.Lang.ModuleChecks {
				if err := runCtx.Err(); err != nil {
					r.ExecutionErrors = append(r.ExecutionErrors, fmt.Sprintf("[%s] check timed out before running (%v)", check.Name, err))
					break
				}
				tool, err := tr.resolve(runDir, check)
				if err != nil {
					if !seenMissing[check.Command] {
						seenMissing[check.Command] = true
						hint := check.InstallHint
						if hint == "" {
							hint = checks.InstallHint(check.Command)
						}
						r.MissingTools = append(r.MissingTools, MissingTool{Name: check.Command, InstallHint: hint})
					}
					continue
				}
				if tool == nil {
					continue
				}

				cc := checks.Check{
					Name:         tool.Name,
					Command:      tool.Command,
					Args:         tool.Args,
					FailOnOutput: tool.FailOnOutput,
				}

				ok, exitCode, output := checks.RunWith(runCtx, runDir, opts.Env, opts.Runner, cc, tool.Args) // Module checks don't get relPaths
				if !ok {
					if exitCode == -1 && (runCtx.Err() != nil || isExecutionTimeoutOutput(output)) {
						r.ExecutionErrors = append(r.ExecutionErrors, fmt.Sprintf("[%s] %s", tool.Name, output))
						continue
					}
					r.Findings = append(r.Findings, Finding{
						Tool:     tool.Name,
						Severity: tool.Severity,
						Message:  output,
					})
				}
			}
		}
	}

	return r, nil
}

func isExecutionTimeoutOutput(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, context.DeadlineExceeded.Error()) ||
		strings.Contains(lower, context.Canceled.Error())
}
