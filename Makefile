# Sagittarius — build and quality targets

GO ?= go
GO_VERSION := 1.27.5
# Pin the toolchain to match go.mod for reproducible builds (local + CI).
# go(1) auto-downloads this version if the system Go is older.
export GOTOOLCHAIN := go$(GO_VERSION)

GOPATH := $(shell $(GO) env GOPATH)
export PATH := $(GOPATH)/bin:$(PATH)

GOLANGCI_LINT := github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.11.0

BIN_DIR := bin
BINARY := $(BIN_DIR)/sagittarius
MODULE := github.com/undeadindustries/sagittarius

# Rebuild when any Go source or module metadata changes (avoid stale bin/sagittarius).
GO_PKG := ./...
GO_SOURCES = $(shell $(GO) list -tags '$(BUILD_TAGS)' -f '{{range .GoFiles}}{{$$.Dir}}/{{.}} {{end}}' $(GO_PKG) 2>/dev/null)

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -ldflags "-X $(MODULE)/internal/version.Version=$(VERSION) \
	-X $(MODULE)/internal/version.Commit=$(COMMIT) \
	-X $(MODULE)/internal/version.BuildDate=$(BUILD_DATE)"

# Strip DWARF/symbol tables from cross-compiled SSH companions (-s -w) just like
# release archives; .go.buildinfo stays intact for ResolveLocalBuild while
# cutting the binary size on disk (~70 MB -> ~46 MB, ~15 MB gzipped over SSH).
REMOTE_LDFLAGS := -ldflags "-s -w \
	-X $(MODULE)/internal/version.Version=$(VERSION) \
	-X $(MODULE)/internal/version.Commit=$(COMMIT) \
	-X $(MODULE)/internal/version.BuildDate=$(BUILD_DATE)"

# BUILD_TAGS selects the embedded find_symbol grammar set. grammar_set_core
# ships the curated Core100 languages (smaller binary) instead of all ~200; the
# release build (.goreleaser.yaml) uses the same tag. Tests use it too so
# coverage matches what ships.
BUILD_TAGS := grammar_set_core
VERSION_STAMP := $(BIN_DIR)/.version-stamp

.PHONY: build test vet lint race clean tools vulncheck e2e e2e-mock e2e-ssh e2e-desktop prompt-eval release-snapshot atif-smoke atif-harbor-validate harbor-binary bench-smoke desktop-frontend desktop-build desktop-test desktop-app desktop-linux-dist remote-binaries wiki-check wiki-build FORCE

build: $(BINARY)

FORCE:

$(VERSION_STAMP): FORCE
	@mkdir -p $(BIN_DIR)
	@want="$(VERSION) $(COMMIT)"; \
	cur=$$(cat $(VERSION_STAMP) 2>/dev/null || true); \
	if [ "$$cur" != "$$want" ]; then printf '%s' "$$want" > $(VERSION_STAMP); fi

$(BINARY): go.mod go.sum $(GO_SOURCES) $(VERSION_STAMP)
	@mkdir -p $(BIN_DIR)
	@tmp="$(BINARY).tmp.$$$$"; \
	if CGO_ENABLED=0 $(GO) build -tags '$(BUILD_TAGS)' $(LDFLAGS) -o "$$tmp" ./cmd/sagittarius; then \
		mv -f "$$tmp" $(BINARY); \
	else \
		rm -f "$$tmp"; exit 1; \
	fi

# Remote-host companions. Dev builds have no GitHub release to download, so
# the daemon uploads a build of the same version to SSH hosts instead
# (internal/remote ResolveLocalBuild looks in bin/remote/ and the .app
# bundle's Contents/Resources/remote/). Same VERSION and LDFLAGS as $(BINARY)
# so the version check accepts them; a stale companion is rejected, never
# uploaded. darwin/arm64 hosts get the client binary itself.
REMOTE_BIN_DIR := $(BIN_DIR)/remote
REMOTE_PLATFORMS ?= linux-amd64 linux-arm64
REMOTE_BINARIES := $(addprefix $(REMOTE_BIN_DIR)/sagittarius-,$(REMOTE_PLATFORMS))

remote-binaries: $(REMOTE_BINARIES)

$(REMOTE_BIN_DIR)/sagittarius-%: go.mod go.sum $(GO_SOURCES) $(VERSION_STAMP)
	@mkdir -p $(REMOTE_BIN_DIR)
	@tmp="$@.tmp.$$$$"; \
	if CGO_ENABLED=0 GOOS=$(word 1,$(subst -, ,$*)) GOARCH=$(word 2,$(subst -, ,$*)) $(GO) build -tags '$(BUILD_TAGS)' $(REMOTE_LDFLAGS) -o "$$tmp" ./cmd/sagittarius; then \
		mv -f "$$tmp" $@; \
	else \
		rm -f "$$tmp"; exit 1; \
	fi

test:
	$(GO) test -tags '$(BUILD_TAGS)' ./...

# e2e runs the live end-to-end suite against real providers using cheap models.
# Requires at least one provider API key (Gemini, OpenAI). Makes billable calls.
# SAGITTARIUS_TEST_REAL_CREDENTIALS lets the test binary read the developer's
# keychain and credentials file to discover keys; every other test run is
# isolated from them. Subprocesses still get a throwaway SAGITTARIUS_HOME.
e2e: $(BINARY)
	SAGITTARIUS_E2E_LIVE=1 SAGITTARIUS_TEST_REAL_CREDENTIALS=1 SAGITTARIUS_BIN=$(abspath $(BINARY)) $(GO) test -count=1 ./tests/e2e/...

# e2e-mock runs the same scenario table against an in-process mock; no keys.
e2e-mock: $(BINARY)
	SAGITTARIUS_E2E_MOCK=1 SAGITTARIUS_BIN=$(abspath $(BINARY)) $(GO) test -count=1 ./tests/e2e/...

# e2e-ssh runs the live OpenSSH E2E test against SAGITTARIUS_E2E_SSH (default: localhost).
SAGITTARIUS_E2E_SSH ?= localhost
e2e-ssh: $(BINARY)
	SAGITTARIUS_E2E_SSH=$(SAGITTARIUS_E2E_SSH) SAGITTARIUS_BIN=$(abspath $(BINARY)) $(GO) test -v -count=1 -run 'TestE2E_LiveSSH' ./tests/e2e/...

# e2e-desktop builds Sagittarius.app and runs the desktop E2E tests with the
# bundle required, so a missing bundle fails instead of skipping (AD-212).
e2e-desktop: desktop-app
	SAGITTARIUS_E2E_MOCK=1 SAGITTARIUS_E2E_REQUIRE_DESKTOP=1 SAGITTARIUS_BIN=$(abspath $(BINARY)) $(GO) test -count=1 -run 'TestE2E_MockDesktop' ./tests/e2e/...

# prompt-eval runs the graded prompt A/B testing harness.
prompt-eval: $(BINARY)
	SAGITTARIUS_PROMPT_EVAL=1 SAGITTARIUS_BIN=$(abspath $(BINARY)) $(GO) test -count=1 ./tests/prompteval/...

vet:
	$(GO) vet -tags '$(BUILD_TAGS)' ./...

lint:
	$(GO) run $(GOLANGCI_LINT) run --build-tags '$(BUILD_TAGS)' ./...
	$(DESKTOP_ENV) $(GO) run -C desktop $(GOLANGCI_LINT) run ./...

race:
	$(GO) test -tags '$(BUILD_TAGS)' -race ./...

clean:
	rm -rf $(BIN_DIR)

# Optional: install dev tools into $(GOPATH)/bin with the local Go toolchain.
tools:
	$(GO) install $(GOLANGCI_LINT)
	$(GO) install $(GOVULNCHECK)

vulncheck:
	$(GO) run $(GOVULNCHECK) -tags '$(BUILD_TAGS)' ./...
	$(DESKTOP_ENV) $(GO) run $(GOVULNCHECK) -C desktop ./...

release-snapshot:
	goreleaser release --snapshot --clean

atif-smoke: $(BINARY)
	SAGITTARIUS_E2E_MOCK=1 SAGITTARIUS_BIN=$(abspath $(BINARY)) $(GO) test -v -count=1 -run TestE2E_MockATIFSmoke ./tests/e2e/...
	@echo "ATIF smoke test passed."

# Opt-in. Installs Harbor in a uv environment and validates the checked-in
# fixture with Harbor's Pydantic Trajectory model (extra=forbid).
atif-harbor-validate:
	uv run --with harbor python integrations/harbor/validate_fixture.py internal/trajectory/testdata/atif_v17.json

# Linux binaries Harbor can upload with --agent-kwarg binary_path=...
# A release tarball is the other install path; it has to include --atif-out.
HARBOR_DIST := dist
harbor-binary:
	mkdir -p $(HARBOR_DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -tags $(BUILD_TAGS) $(LDFLAGS) -o $(HARBOR_DIST)/sagittarius-linux-amd64 ./cmd/sagittarius
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -tags $(BUILD_TAGS) $(LDFLAGS) -o $(HARBOR_DIST)/sagittarius-linux-arm64 ./cmd/sagittarius

# Opt-in hello-world trial. Needs Docker, uv, and OPENROUTER_API_KEY.
# BENCH_MODEL overrides the OpenRouter model. A local server is a separate
# invocation; see docs/benchmarks.md.
BENCH_JOBS := /tmp/sagittarius-bench-smoke
BENCH_MODEL ?= openrouter/deepseek/deepseek-chat
BENCH_ARCH := $(shell uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')
bench-smoke: harbor-binary
	@test -n "$$OPENROUTER_API_KEY" || { echo "OPENROUTER_API_KEY is required"; exit 1; }
	rm -rf $(BENCH_JOBS)
	PYTHONPATH=. uv run --with harbor harbor run \
		-t hello-world/hello-world \
		--jobs-dir $(BENCH_JOBS) \
		--agent integrations.harbor.sagittarius_agent:Sagittarius \
		-m $(BENCH_MODEL) \
		--agent-kwarg binary_path=$(abspath $(HARBOR_DIST))/sagittarius-linux-$(BENCH_ARCH) \
		--ae OPENROUTER_API_KEY=$$OPENROUTER_API_KEY
	@traj=$$(find $(BENCH_JOBS) -path '*/agent/trajectory.json' | head -n 1); \
		test -n "$$traj" || { echo "agent/trajectory.json was not written"; exit 1; }; \
		uv run --with harbor python integrations/harbor/validate_fixture.py "$$traj"

DESKTOP_BIN := $(BIN_DIR)/sagittarius-desktop
DESKTOP_APP := $(BIN_DIR)/Sagittarius.app
# Override with a persistent Keychain Code Signing identity (for example
# "Sagittarius Local Dev") so macOS TCC permissions survive rebuilds.
# Pass CODESIGN_IDENTITY="Developer ID Application: ..." (or a local self-signed
# cert) to override ad-hoc signing. Non-ad-hoc identities automatically enable
# Hardened Runtime and a secure timestamp for Apple notarization.
CODESIGN_IDENTITY ?= -
CODESIGN_KEYCHAIN ?=
CODESIGN_ARGS = --force --sign "$(CODESIGN_IDENTITY)" \
	$(if $(filter-out -,$(CODESIGN_IDENTITY)),--options runtime --timestamp) \
	$(if $(CODESIGN_KEYCHAIN),--keychain "$(CODESIGN_KEYCHAIN)")
# HOST_OS picks per-platform desktop toolchain settings. macOS and Linux need
# cgo (AppKit / GTK4+WebKitGTK 6); Windows Wails is pure Go. DESKTOP_TAGS=gtk3
# builds against GTK3 + WebKit2GTK 4.1 for older distributions.
HOST_OS := $(shell $(GO) env GOOS)
DESKTOP_TAGS ?=
DESKTOP_RACE := -race
DESKTOP_TAGS_FLAG := $(if $(DESKTOP_TAGS),-tags $(DESKTOP_TAGS),)
ifeq ($(HOST_OS),darwin)
DESKTOP_ENV := MACOSX_DEPLOYMENT_TARGET=13.0 CGO_ENABLED=1
DESKTOP_LDFLAGS := -ldflags "-X main.BuildVersion=$(VERSION) -extldflags '-Wl,-platform_version,macos,13.0,13.0'"
else ifeq ($(HOST_OS),windows)
DESKTOP_ENV := CGO_ENABLED=0
# The race detector needs cgo, which the pure-Go Windows build turns off.
DESKTOP_RACE :=
DESKTOP_LDFLAGS := -ldflags "-X main.BuildVersion=$(VERSION) -H=windowsgui"
DESKTOP_BIN := $(BIN_DIR)/sagittarius-desktop.exe
else
DESKTOP_ENV := CGO_ENABLED=1
DESKTOP_LDFLAGS := -ldflags "-X main.BuildVersion=$(VERSION)"
endif

DESKTOP_HELPER := $(DESKTOP_APP)/Contents/Helpers/sagittarius
DESKTOP_ICNS := $(BIN_DIR)/Sagittarius.icns
# npm ci writes this hidden lockfile; it is the stamp for an up-to-date install.
DESKTOP_NODE_STAMP := desktop/frontend/node_modules/.package-lock.json

$(DESKTOP_NODE_STAMP): desktop/frontend/package-lock.json
	npm --prefix desktop/frontend ci

desktop-frontend: $(DESKTOP_NODE_STAMP)
	npm --prefix desktop/frontend run typecheck
	npm --prefix desktop/frontend run build

desktop-build: desktop-frontend
	@mkdir -p $(BIN_DIR)
	$(DESKTOP_ENV) $(GO) build -C desktop $(DESKTOP_TAGS_FLAG) $(DESKTOP_LDFLAGS) -o $(abspath $(DESKTOP_BIN)) .

desktop-test: desktop-frontend
	npm --prefix desktop/frontend test
	$(DESKTOP_ENV) $(GO) test -C desktop $(DESKTOP_TAGS_FLAG) $(DESKTOP_RACE) ./...

$(DESKTOP_ICNS): desktop/internal/appicon/appicon.go desktop/internal/appicon/icns.go desktop/internal/appicon/ico.go desktop/cmd/genicon/main.go
	$(GO) run -C desktop ./cmd/genicon -icns $(abspath $(DESKTOP_ICNS))

# The bundle ships the CLI at Contents/Helpers/sagittarius so the GUI can
# auto-spawn a daemon of the same build. It must never live in Contents/MacOS:
# APFS is case-insensitive, so MacOS/sagittarius would alias the GUI's own
# MacOS/Sagittarius executable (the AD-212 self-spawn storm).
#
# Contents/Resources/remote/ carries the remote-host companions so a dev
# build can install itself on Linux SSH hosts (see remote-binaries).
desktop-app: desktop-build $(BINARY) $(REMOTE_BINARIES) $(DESKTOP_ICNS)
	@rm -rf $(DESKTOP_APP)
	@mkdir -p $(DESKTOP_APP)/Contents/MacOS $(DESKTOP_APP)/Contents/Resources/remote $(DESKTOP_APP)/Contents/Helpers
	@cp $(REMOTE_BINARIES) $(DESKTOP_APP)/Contents/Resources/remote/
	@sed 's|0\.30\.0-dev|$(patsubst v%,%,$(VERSION))|g' desktop/Info.plist > $(DESKTOP_APP)/Contents/Info.plist
	@cp $(DESKTOP_BIN) $(DESKTOP_APP)/Contents/MacOS/Sagittarius
	@cp $(BINARY) $(DESKTOP_HELPER)
	@cp $(DESKTOP_ICNS) $(DESKTOP_APP)/Contents/Resources/Sagittarius.icns
	@test "$$($(DESKTOP_HELPER) --daemon-protocol)" = "2" || { echo "bundled CLI failed the daemon protocol probe"; exit 1; }
	@if command -v codesign >/dev/null 2>&1; then \
		codesign $(CODESIGN_ARGS) $(DESKTOP_HELPER) && \
		codesign $(CODESIGN_ARGS) $(DESKTOP_APP) && \
		codesign --verify --strict $(DESKTOP_APP); \
	fi

# desktop-macos-dmg packages an already-built bin/Sagittarius.app into a
# drag-and-drop DMG with an /Applications shortcut (macOS only).
MACOS_DMG ?= dist/macos/sagittarius-desktop_$(patsubst v%,%,$(VERSION))_darwin_arm64.dmg
desktop-macos-dmg:
	@test "$(HOST_OS)" = "darwin" || { echo "desktop-macos-dmg must run on macOS (host is $(HOST_OS))"; exit 1; }
	@test -d "$(DESKTOP_APP)" || { echo "missing $(DESKTOP_APP); run make desktop-app first"; exit 1; }
	@rm -rf "$(BIN_DIR)/dmg-stage" "$(MACOS_DMG)"
	@mkdir -p "$(BIN_DIR)/dmg-stage" "$$(dirname "$(MACOS_DMG)")"
	@ditto "$(DESKTOP_APP)" "$(BIN_DIR)/dmg-stage/Sagittarius.app"
	@ln -s /Applications "$(BIN_DIR)/dmg-stage/Applications"
	@hdiutil create -volname "Sagittarius" -srcfolder "$(BIN_DIR)/dmg-stage" -ov -format UDZO "$(MACOS_DMG)"
	@rm -rf "$(BIN_DIR)/dmg-stage"
	@if [ "$(CODESIGN_IDENTITY)" != "-" ] && command -v codesign >/dev/null 2>&1; then \
		codesign --force --sign "$(CODESIGN_IDENTITY)" --timestamp $(if $(CODESIGN_KEYCHAIN),--keychain "$(CODESIGN_KEYCHAIN)") "$(MACOS_DMG)"; \
	fi

# desktop-linux-dist packages the Linux desktop release (.deb + .tar.gz) for
# the host architecture. It must run on Linux because the GUI needs cgo
# against GTK4/WebKitGTK 6 (or GTK3 with DESKTOP_TAGS=gtk3).
LINUX_DIST_DIR := dist/linux
LINUX_ICON_DIR := $(BIN_DIR)/linux-icons
LINUX_ICON_SIZES := 64 128 256 512
desktop-linux-dist: desktop-build $(BINARY)
	@test "$(HOST_OS)" = "linux" || { echo "desktop-linux-dist must run on Linux (host is $(HOST_OS))"; exit 1; }
	@for s in $(LINUX_ICON_SIZES); do \
		$(GO) run -C desktop ./cmd/genicon -png $(abspath $(LINUX_ICON_DIR))/$$s.png -size $$s || exit 1; \
	done
	$(GO) run ./scripts/linuxpkg -cli $(BINARY) -desktop $(DESKTOP_BIN) \
		-desktop-file packaging/linux/com.undeadindustries.sagittarius.desktop \
		-icons $(LINUX_ICON_DIR) -version $(VERSION) -arch $$($(GO) env GOARCH) -out $(LINUX_DIST_DIR)

wiki-check:
	$(GO) run ./scripts/wikisync -repo-root . -docs docs -check

wiki-build:
	$(GO) run ./scripts/wikisync -repo-root . -docs docs -out $(BIN_DIR)/wiki
