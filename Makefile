BINARY  := image-forge
DIST    := dist
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

# The real diffusion runtime (stable-diffusion.cpp + ggml + Metal) is linked in
# only under the `cgo_sdcpp` build tag. `make build-engine` builds the sd.cpp
# static libraries first (via `deps`, which needs cmake + the Metal Toolchain),
# then links them into a single Go binary. Without the tag, `make build`
# produces a binary whose engine returns ErrNoRuntime — useful for scaffold work
# and toolchain-less CI.

SD_DIR   := third_party/stable-diffusion.cpp
SD_BUILD := $(SD_DIR)/build
SD_LIB   := $(SD_BUILD)/libstable-diffusion.a

# __FILE__ in the C++ sources is this machine's absolute path; -trimpath reaches
# Go code only, so the compiler is told to write ~ for the home directory.
# Objective-C has cmake flags of its own; the Metal backends are written in it.
PREFIX_MAP  := -ffile-prefix-map=$(HOME)=~
PREFIX_ARGS := $(foreach l,C CXX OBJC OBJCXX,-DCMAKE_$(l)_FLAGS="$(PREFIX_MAP)")

# Parallel compile jobs for the sd.cpp build. Bounded on purpose: an unbounded
# `-j` starts one compiler per translation unit at once and takes every core
# (and a lot of memory) for many minutes. Override with `make deps SD_JOBS=8`.
SD_JOBS ?= 4

# Exclude the vendored sd.cpp submodule from go tooling (it carries stray Go
# files, e.g. libwebp swig bindings, that are not part of this module).
PKGS := $(shell go list ./... 2>/dev/null | grep -v '/third_party/')

# macOS Developer ID signing / notarization (see scripts/). Defaults match any
# Developer ID Application cert and the org-standard notary profile.
CODESIGN_IDENTITY ?= Developer ID Application
NOTARY_PROFILE    ?= nlink-jp-notary

.PHONY: build build-engine build-all package verify-release verify-vendor deps test test-engine fmt vet clean clean-deps vuln

## build: scaffold binary (no diffusion runtime)
build:
	@mkdir -p $(DIST)
	CGO_ENABLED=1 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY) .

## build-engine: full binary with the statically-linked sd.cpp runtime
build-engine: deps verify-vendor
	@mkdir -p $(DIST)
	@# go build does not look at the static libraries: with only those changed it
	@# keeps the binary that is already there, linked against the old ones.
	@rm -f $(DIST)/$(BINARY)
	CGO_ENABLED=1 go build -trimpath -tags cgo_sdcpp -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY) .

## deps: build stable-diffusion.cpp into static libraries (Metal backend).
## Always runs: the local patches (third_party/patches/series, ADR-0011) are
## applied first, and cmake decides what is stale — so a moved submodule pin, a
## changed patch or a library built before a patch can never be linked as is.
## An up-to-date tree costs a few seconds. A tree configured without the prefix
## map is configured again: cmake keeps the flags it was configured with, and
## that tree would go on putting this machine's paths into the release.
deps:
	@scripts/vendor-patches.sh apply
	@grep -qs "^CMAKE_OBJCXX_FLAGS:.*$(PREFIX_MAP)" $(SD_BUILD)/CMakeCache.txt || cmake -S $(SD_DIR) -B $(SD_BUILD) -DCMAKE_BUILD_TYPE=Release \
		$(PREFIX_ARGS) \
		-DSD_METAL=ON -DSD_BUILD_SHARED_LIBS=OFF -DSD_BUILD_EXAMPLES=OFF -DSD_WEBP=OFF -DSD_WEBM=OFF
	@cmake --build $(SD_BUILD) --config Release -j $(SD_JOBS)

## verify-vendor: the vendored trees are exactly the pinned upstream plus the
## recorded patches (scripts/vendor-patches.sh says what is compared). Runs on
## every engine build.
verify-vendor:
	@scripts/vendor-patches.sh verify

## build-all: release binary. This tool is CGO + Metal, so Apple Silicon
## (darwin/arm64) ONLY — cross-compilation is impossible (Metal has no
## Linux/Windows/amd64 target), a deliberate scope decision (see the RFP).
build-all: build-engine
	@scripts/codesign-darwin.sh $(DIST)/$(BINARY) "$(CODESIGN_IDENTITY)" "$(BINARY)"

## vuln: known vulnerabilities in the modules and the standard library this
## build uses (govulncheck). `package` depends on it, so a release cannot be
## built past a finding. It needs the network, and its database changes under
## an unchanged tree: a finding can appear without a commit. It scans what the
## release links: the packages `make test` covers, under the engine's build tag.
## That needs the sd.cpp headers from the submodule, not the built libraries.
vuln:
	govulncheck -tags cgo_sdcpp $(PKGS)

## package: signed + notarized release zip
## (image-forge-v<version>-darwin-arm64.zip; canonical binary + README.md
## + LICENSE inside, per the org Release Archive Standard).
package: vuln build-all
	@cd $(DIST) && cp ../README.md ../LICENSE . \
		&& zip -j $(BINARY)-$(VERSION)-darwin-arm64.zip $(BINARY) README.md LICENSE \
		&& rm -f README.md LICENSE
	@scripts/notarize-darwin.sh $(DIST)/$(BINARY)-$(VERSION)-darwin-arm64.zip "$(NOTARY_PROFILE)"

## verify-release: refuse to release an un-notarized zip (marker gate)
## verify-release: refuse to release a zip that is un-notarized, stale, does
## not unpack, does not run, or holds a build from another tag. Every step
## fails closed; only the spctl line is informational.
verify-release:
	@test -f "$(DIST)/$(BINARY)-$(VERSION)-darwin-arm64.zip.notarized" || { \
		echo "verify-release: FAIL — $(BINARY)-$(VERSION)-darwin-arm64.zip has no notarization marker."; \
		echo "  make package must end with '[notarize] ...: Accepted'. Do not upload this zip."; \
		exit 1; }
	@test "$(DIST)/$(BINARY)-$(VERSION)-darwin-arm64.zip.notarized" -nt "$(DIST)/$(BINARY)-$(VERSION)-darwin-arm64.zip" || { \
		echo "verify-release: FAIL — the zip was rebuilt after its marker (re-run make package)."; \
		exit 1; }
	@tmp=$$(mktemp -d); rc=0; \
		if ! unzip -oq "$(DIST)/$(BINARY)-$(VERSION)-darwin-arm64.zip" -d "$$tmp"; then \
			echo "verify-release: FAIL — the zip does not unpack. Do not upload it."; rc=1; \
		elif ! out=$$("$$tmp/$(BINARY)" --version 2>&1); then \
			echo "verify-release: FAIL — the packaged binary does not run:"; \
			echo "  $$out"; rc=1; \
		elif ! printf '%s\n' "$$out" | grep -qF "$(VERSION)"; then \
			echo "verify-release: FAIL — the packaged binary reports \"$$out\", not $(VERSION)."; \
			echo "  The zip holds a build from another tag (re-run make package)."; rc=1; \
		else \
			echo "  $$out"; \
			spctl -a -vv -t install "$$tmp/$(BINARY)" 2>&1 | head -2 || true; \
		fi; \
		rm -rf "$$tmp"; \
		exit $$rc
	@scripts/verify-build-paths.py "$(DIST)" "$(VERSION)"
	@echo "verify-release: OK ($(VERSION), notarized, unpacks, runs, reports its version)"

test:
	go test $(PKGS)

## test-engine: the engine package's tests against the linked sd.cpp — the
## names image-forge offers and, with IMAGE_FORGE_TEST_MODELS_DIR set to the
## models folder (sd35-medium and sd15-emaonly pulled), that the SLG program
## renders what sd_generate_image renders (ADR-0014) and that quantizing
## works. Run it whenever the sd.cpp pin moves.
test-engine: deps verify-vendor
	CGO_ENABLED=1 go test -tags cgo_sdcpp -count=1 -v ./internal/engine/ -run 'Sdcpp'


fmt:
	go fmt $(PKGS)

vet:
	go vet $(PKGS)

clean:
	rm -rf $(DIST)

## clean-deps: remove the sd.cpp build tree
clean-deps:
	rm -rf $(SD_BUILD)

# Homebrew tap generation (see scripts/release-brew.mk). After `make package`,
# `make brew` generates this formula from the built darwin-arm64 zip into the
# local nlink-jp/homebrew-tap checkout. The package target is unchanged.
BREW_KIND := formula
BREW_DESC := Local diffusion image-generation engine and model manager
include scripts/release-brew.mk
