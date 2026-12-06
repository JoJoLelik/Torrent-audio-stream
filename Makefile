MODULE  := torrent-audio-stream
BINARY  := tas
# Nothing here is typed in by hand. VERSION is the newest release heading in
# CHANGELOG.md, the file that has to be edited to ship anyway. BUILD is the
# commit and whether the tree was dirty, which tells two binaries reporting the
# same release apart. Both are a convenience: internal/version falls back to
# the VCS metadata the Go toolchain embeds, so a plain `go build` still reports
# something true.
# The escaped hashes and tr instead of a sed capture group are make quirks: an
# unescaped '#' starts a comment even inside quotes, and $(shell ...) ends at
# the first unbalanced ')'.
VERSION ?= $(shell grep -m1 -oE '^\#\# \[[0-9]+\.[0-9]+\.[0-9]+' CHANGELOG.md | tr -dc '0-9.')
BUILD   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo unknown)
LDFLAGS := -X '$(MODULE)/internal/version.Version=$(VERSION)' \
           -X '$(MODULE)/internal/version.Build=$(BUILD)'
DIST    := dist
# -trimpath: no paths of the machine that built it in the binary (stack
# traces name files from the module root).

.PHONY: build
build: build-windows build-linux build-darwin

.PHONY: build-windows
build-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-H windowsgui $(LDFLAGS)" -o $(DIST)/windows_amd64/$(BINARY).exe ./cmd/tas
	cp packaging/QUICKSTART.md packaging/FEATURES.md CHANGELOG.md $(DIST)/windows_amd64/

.PHONY: build-linux
build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/linux_amd64/$(BINARY) ./cmd/tas

# macOS: Apple silicon and Intel. The linker signs an arm64 binary ad hoc,
# which macOS requires to run it; there is no Apple developer signature.
.PHONY: build-darwin
build-darwin:
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/darwin_arm64/$(BINARY) ./cmd/tas
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/darwin_amd64/$(BINARY) ./cmd/tas

## package: build and pack each platform into an archive for testers
# One folder in each archive: the program keeps its data and settings
# beside itself, so unpacked it is whole in that folder.
# The archives of earlier releases go: only the current one is handed out.
PKG := $(BINARY)-$(VERSION)
DOCS := packaging/QUICKSTART.md=QUICKSTART.md packaging/FEATURES.md=FEATURES.md CHANGELOG.md=CHANGELOG.md LICENSE=LICENSE.txt \
	internal/ape/LICENSE=LICENSE-LGPL-2.1.txt pkg/supportreport/LICENSE=LICENSE-SUPPORTREPORT.txt \
	$(DIST)/THIRD_PARTY_LICENSES.txt=THIRD_PARTY_LICENSES.txt
.PHONY: package
package: build licenses
	rm -f $(filter-out $(DIST)/$(PKG)-%,$(wildcard $(DIST)/$(BINARY)-*.zip $(DIST)/$(BINARY)-*.tar.gz $(DIST)/$(BINARY)-*-SHA256SUMS))
	go run ./tools/pack -o $(DIST)/$(PKG)-windows-amd64.zip -dir $(PKG) \
		$(DIST)/windows_amd64/$(BINARY).exe=$(BINARY).exe $(DOCS)
	go run ./tools/pack -o $(DIST)/$(PKG)-linux-amd64.tar.gz -dir $(PKG) \
		$(DIST)/linux_amd64/$(BINARY)=$(BINARY) $(DOCS)
	go run ./tools/pack -o $(DIST)/$(PKG)-macos-arm64.tar.gz -dir $(PKG) \
		$(DIST)/darwin_arm64/$(BINARY)=$(BINARY) $(DOCS)
	go run ./tools/pack -o $(DIST)/$(PKG)-macos-amd64.tar.gz -dir $(PKG) \
		$(DIST)/darwin_amd64/$(BINARY)=$(BINARY) $(DOCS)
	cd $(DIST) && sha256sum $(PKG)-windows-amd64.zip $(PKG)-linux-amd64.tar.gz \
		$(PKG)-macos-arm64.tar.gz $(PKG)-macos-amd64.tar.gz >$(PKG)-SHA256SUMS
	@echo "  $(DIST)/$(PKG)-windows-amd64.zip"
	@echo "  $(DIST)/$(PKG)-linux-amd64.tar.gz"
	@echo "  $(DIST)/$(PKG)-macos-arm64.tar.gz"
	@echo "  $(DIST)/$(PKG)-macos-amd64.tar.gz"
	@echo "  $(DIST)/$(PKG)-SHA256SUMS"

## licenses: the licenses of everything linked in, for the archives
.PHONY: licenses
licenses:
	go run ./tools/licenses -o $(DIST)/THIRD_PARTY_LICENSES.txt windows linux darwin

## hooks: commit checks (tools/commits, tools/wordcheck) for this clone
.PHONY: hooks
hooks:
	git config core.hooksPath .githooks

## wordcheck: no names from the local .wordcheck in the repository
.PHONY: wordcheck
wordcheck:
	go run ./tools/wordcheck

## check-bump: the CHANGELOG's version is the one the commits call for
.PHONY: check-bump
check-bump:
	go run ./tools/commits check $(VERSION)

## check-public: the committed tree alone, without the files git ignores,
## builds and passes its tests
.PHONY: check-public
check-public:
	@tmp=$$(mktemp -d) && trap 'rm -rf "$$tmp"' EXIT && \
	git clone -q . "$$tmp" && cd "$$tmp" && go vet ./... && \
	{ go test -count=1 ./... >"$$tmp/test.log" 2>&1 || { grep -aE -- '--- FAIL|_test.go:|^FAIL|panic' "$$tmp/test.log"; exit 1; }; } && \
	echo "public tree: builds, tests pass"

.PHONY: test
test:
	go test -count=1 ./...

.PHONY: lint
lint: check-version
	@out=$$(gofmt -l $$(go list -f '{{.Dir}}' ./...)); if [ -n "$$out" ]; then echo "unformatted files:"; echo "$$out"; exit 1; fi
	go vet ./...

## version: print what this build would call itself
.PHONY: version
version:
	@echo "$(VERSION) ($(BUILD))"

## check-version: fail if a git tag names a release CHANGELOG.md never mentions
# Not "the newest tag must equal the CHANGELOG version": between releases the
# CHANGELOG is ahead of the tags. What is always wrong is a tagged release the
# CHANGELOG has no entry for.
.PHONY: check-version
check-version:
	@if [ -z "$(VERSION)" ]; then \
		echo "no release heading found in CHANGELOG.md (expected a '\#\# [x.y.z]' line)"; exit 1; \
	fi
	@tag=$$(git describe --tags --abbrev=0 2>/dev/null | sed 's/^v//'); \
	if [ -n "$$tag" ] && ! grep -q "^\#\# \[$$tag\]" CHANGELOG.md; then \
		echo "git tag v$$tag has no entry in CHANGELOG.md"; exit 1; \
	fi

## check-untagged: fail if the CHANGELOG's newest release is already tagged
.PHONY: check-untagged
check-untagged:
	@if git rev-parse -q --verify "refs/tags/v$(VERSION)" >/dev/null; then \
		echo "v$(VERSION) is already tagged - add a new CHANGELOG.md entry first"; exit 1; \
	fi

## check-clean: fail if the working tree has uncommitted changes
# A build from a dirty tree gets a "-dirty" id and can't be rebuilt from git,
# so it isn't a release.
.PHONY: check-clean
check-clean:
	@if [ -n "$$(git status --porcelain)" ]; then \
		echo "working tree is dirty - commit or stash before releasing:"; \
		git status --short; exit 1; \
	fi

## tag: create the annotated git tag for the CHANGELOG's newest release
.PHONY: tag
tag: check-version check-untagged
	git tag -a "v$(VERSION)" -m "tas $(VERSION)"
	@echo "tagged v$(VERSION)"

## release: verify, test, tag and build the release named by CHANGELOG.md
# Tagging comes before the build so that `git describe` yields the tag and the
# binary reports the release cleanly. The build is a sub-make because LDFLAGS
# is expanded once at parse time and has to be recomputed after the tag exists.
.PHONY: release
release: check-clean check-version check-untagged check-bump wordcheck lint test check-public
	@echo "releasing $(VERSION)"
	git tag -a "v$(VERSION)" -m "tas $(VERSION)"
	@"$(MAKE)" --no-print-directory package || { \
		echo "build failed after tagging; remove the tag with: git tag -d v$(VERSION)"; exit 1; \
	}
	@echo
	@echo "released $(VERSION):"
	@case "$$(uname -s 2>/dev/null)" in \
		Linux) ./$(DIST)/linux_amd64/$(BINARY) version ;; \
		*) "./$(DIST)/windows_amd64/$(BINARY).exe" version ;; \
	esac
	@echo
	@echo "  $(DIST)/windows_amd64/$(BINARY).exe"
	@echo "  $(DIST)/linux_amd64/$(BINARY)"
	@echo "  $(DIST)/$(PKG)-windows-amd64.zip (for testers)"
	@echo "  $(DIST)/$(PKG)-linux-amd64.tar.gz"

## audit: race tests with coverage, golangci-lint (with gosec), govulncheck,
## trivy, deadcode, module checks; needs Docker only, reports in reports/
.PHONY: audit
audit:
	sh tools/audit/audit.sh

.PHONY: clean
clean:
	rm -rf $(DIST)

# Local targets, kept out of the repository.
-include local.mk
