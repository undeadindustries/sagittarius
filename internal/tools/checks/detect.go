// Package checks detects a project's language stack from its root marker files
// and builds an ordered plan of external verification commands (lint, format
// check, type check, build, test). It is a leaf package: it knows command
// recipes and install hints but executes nothing, so it stays trivially
// testable and lets internal/tools own subprocess execution and gating.
package checks

import (
	"io/fs"
	"os"
	"path/filepath"
)

// Check is a single verification command in a stack's plan.
type Check struct {
	// Name is the logical step: "lint", "format", "typecheck", "build", "test".
	Name string
	// Command is the executable looked up on PATH (e.g. "go", "golangci-lint").
	Command string
	// Args are passed verbatim to Command.
	Args []string
	// Mutates is true when the command rewrites files (fix mode); such checks
	// are only emitted when Detect is called with fix=true.
	Mutates bool
	// FileScoped is true when Args end in a target list that may be narrowed to
	// caller-supplied paths instead of the default whole-tree target.
	FileScoped bool
	// Extensions lists the file extensions (lowercase, with the dot) a
	// file-scoped check can read. Caller paths are filtered to these before
	// they replace the default target: tools like mypy parse every argument
	// as source, so `mypy pyproject.toml` reports a bogus syntax error. Empty
	// means every file is accepted.
	Extensions []string
	// FailOnOutput marks checks whose exit code is 0 even on findings (e.g.
	// `gofmt -l`); the runner treats non-empty output as a failure.
	FailOnOutput bool
	// Advisory marks style-only checks whose failure is still reported in the
	// check list (`ok: false`, `advisory: true`) without flipping `all_ok` to
	// false on read-only verification runs.
	Advisory bool
	// CrossFile is true when a file-scoped check still resolves cross-file
	// imports into sibling files (for example mypy). Skipped inside write-leased
	// coding subagents so unleased sibling edits cannot fail a worker's checks.
	CrossFile bool
}

// Plan is the ordered set of checks for a detected stack. Stack is empty when
// no known marker is found.
type Plan struct {
	Stack  string
	Checks []Check
}

// Detect inspects root for stack markers and returns the matching check plan.
// When fix is true, format/lint steps use their mutating (auto-fix) variants;
// build/test/typecheck steps are unaffected. The first matching marker wins, so
// polyglot repos resolve to a single primary stack (callers can run additional
// checks via the shell).
func Detect(root string, fix bool) Plan {
	return DetectWithStat(root, fix, os.Stat)
}

// DetectWithStat is Detect parameterized over stat so callers with a custom
// filesystem/Host do not touch the local OS directly.
func DetectWithStat(root string, fix bool, stat func(string) (fs.FileInfo, error)) Plan {
	if stat == nil {
		stat = os.Stat
	}
	has := func(name string) bool {
		_, err := stat(filepath.Join(root, name))
		return err == nil
	}
	switch {
	case has("go.mod"):
		return goPlan(fix)
	case has("package.json"):
		return nodePlanWithStat(fix, has)
	case has("pyproject.toml"), has("requirements.txt"), has("setup.py"), has("setup.cfg"):
		return pythonPlan(fix)
	case has("Cargo.toml"):
		return rustPlan(fix)
	default:
		return Plan{}
	}
}

// InstallHint returns a one-line install suggestion for a missing command, or
// "" when no hint is known.
func InstallHint(command string) string {
	switch command {
	case "go", "gofmt":
		return "install the Go toolchain from https://go.dev/dl/"
	case "golangci-lint":
		return "go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest"
	case "eslint":
		return "npm install --save-dev eslint"
	case "prettier":
		return "npm install --save-dev prettier"
	case "tsc":
		return "npm install --save-dev typescript"
	case "ruff":
		return "pip install ruff"
	case "mypy":
		return "pip install mypy"
	case "cargo", "cargo-clippy", "rustfmt":
		return "install Rust via https://rustup.rs"
	case "crontab":
		return "install cronie or another cron package"
	case "clang-format":
		return "install clang-format"
	case "clang-tidy":
		return "install clang-tidy"
	case "google-java-format":
		return "install google-java-format"
	case "ktlint":
		return "install ktlint"
	case "php":
		return "install php"
	case "dotnet":
		return "install dotnet sdk"
	case "rubocop", "ruby":
		return "gem install rubocop"
	case "shellcheck", "bash":
		return "install shellcheck"
	case "shfmt":
		return "install shfmt"
	case "python", "python3":
		return "install python"
	case "node":
		return "install nodejs"
	case "yamllint":
		return "pip install yamllint"
	case "ansible-lint":
		return "pip install ansible-lint"
	case "hadolint":
		return "install hadolint"
	case "systemd-analyze":
		return "linux only"
	case "jq":
		return "install jq"
	case "taplo":
		return "install taplo"
	case "terraform":
		return "install terraform"
	case "tflint":
		return "install tflint"
	default:
		return ""
	}
}

// File types each file-scoped tool reads. Kept to what the tool parses by
// default so a narrowed run never hands it a file it rejects.
var (
	goExtensions       = []string{".go"}
	pythonExtensions   = []string{".py", ".pyi"}
	ruffExtensions     = []string{".py", ".pyi", ".ipynb"}
	scriptExtensions   = []string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts"}
	prettierExtensions = []string{
		".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts",
		".json", ".jsonc", ".json5", ".css", ".scss", ".less", ".html", ".vue",
		".md", ".mdx", ".yaml", ".yml", ".graphql", ".gql", ".hbs", ".handlebars",
	}
)

func goPlan(fix bool) Plan {
	format := Check{Name: "format", Command: "gofmt", Args: []string{"-l", "."}, FileScoped: true, Extensions: goExtensions, FailOnOutput: true, Advisory: true}
	if fix {
		format = Check{Name: "format", Command: "gofmt", Args: []string{"-w", "."}, FileScoped: true, Extensions: goExtensions, Mutates: true}
	}
	lint := Check{Name: "lint", Command: "golangci-lint", Args: []string{"run", "./..."}}
	if fix {
		lint = Check{Name: "lint", Command: "golangci-lint", Args: []string{"run", "--fix", "./..."}, Mutates: true}
	}
	return Plan{
		Stack: "go",
		Checks: []Check{
			format,
			{Name: "vet", Command: "go", Args: []string{"vet", "./..."}},
			lint,
			{Name: "build", Command: "go", Args: []string{"build", "./..."}},
			{Name: "test", Command: "go", Args: []string{"test", "./..."}},
		},
	}
}

func nodePlan(root string, fix bool) Plan {
	return nodePlanWithStat(fix, func(name string) bool {
		_, err := os.Stat(filepath.Join(root, name))
		return err == nil
	})
}

func nodePlanWithStat(fix bool, has func(string) bool) Plan {
	lint := Check{Name: "lint", Command: "eslint", Args: []string{"."}, FileScoped: true, Extensions: scriptExtensions}
	if fix {
		lint = Check{Name: "lint", Command: "eslint", Args: []string{"--fix", "."}, FileScoped: true, Extensions: scriptExtensions, Mutates: true}
	}
	format := Check{Name: "format", Command: "prettier", Args: []string{"--check", "."}, FileScoped: true, Extensions: prettierExtensions, Advisory: true}
	if fix {
		format = Check{Name: "format", Command: "prettier", Args: []string{"--write", "."}, FileScoped: true, Extensions: prettierExtensions, Mutates: true}
	}
	plan := Plan{Stack: "node", Checks: []Check{lint, format}}
	// Type check only when the project is configured for TypeScript.
	if has("tsconfig.json") {
		plan.Checks = append(plan.Checks, Check{Name: "typecheck", Command: "tsc", Args: []string{"--noEmit"}})
	}
	return plan
}

func pythonPlan(fix bool) Plan {
	lint := Check{Name: "lint", Command: "ruff", Args: []string{"check", "."}, FileScoped: true, Extensions: ruffExtensions}
	if fix {
		lint = Check{Name: "lint", Command: "ruff", Args: []string{"check", "--fix", "."}, FileScoped: true, Extensions: ruffExtensions, Mutates: true}
	}
	format := Check{Name: "format", Command: "ruff", Args: []string{"format", "--check", "."}, FileScoped: true, Extensions: ruffExtensions, Advisory: true}
	if fix {
		format = Check{Name: "format", Command: "ruff", Args: []string{"format", "."}, FileScoped: true, Extensions: ruffExtensions, Mutates: true}
	}
	return Plan{
		Stack: "python",
		Checks: []Check{
			lint,
			format,
			{Name: "typecheck", Command: "mypy", Args: []string{"."}, FileScoped: true, Extensions: pythonExtensions, CrossFile: true},
		},
	}
}

func rustPlan(fix bool) Plan {
	format := Check{Name: "format", Command: "cargo", Args: []string{"fmt", "--check"}, Advisory: true}
	if fix {
		format = Check{Name: "format", Command: "cargo", Args: []string{"fmt"}, Mutates: true}
	}
	return Plan{
		Stack: "rust",
		Checks: []Check{
			format,
			{Name: "lint", Command: "cargo", Args: []string{"clippy"}},
			{Name: "test", Command: "cargo", Args: []string{"test"}},
		},
	}
}
