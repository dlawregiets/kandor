PREFIX ?= $(HOME)/.local
BINDIR ?= $(PREFIX)/bin
DESTDIR ?=
INSTALL ?= install

PROG := kandor

# The release workflow passes VERSION from the version file. Local builds
# derive it from git so the binary shows a dirty or untagged tree.
VERSION_FILE := $(shell cat VERSION)
VERSION ?= $(shell v=$$(git describe --tags --always --dirty 2>/dev/null) || v=$(VERSION_FILE); echo "$${v#v}")
LDFLAGS ?=
LDFLAGS += -X github.com/dlawregiets/kandor/internal/app.version=$(VERSION)

.PHONY: all help build install uninstall lint test check changelog release

all: help

help:
	@printf '%s\n' \
	  'Usage: make [target]' \
	  '' \
	  'Targets:' \
	  '  build      Build bin/$(PROG)' \
	  '  install    Build and install $(PROG) to $(BINDIR)' \
	  '  uninstall  Remove $(PROG) from $(BINDIR)' \
	  '  lint       Run golangci-lint' \
	  '  test       Run go vet and the Go tests' \
	  '  check      Run build, lint, test, the static check and the smoke tests' \
	  '  changelog  Add CHANGELOG.md sections for tags that have none' \
	  '  release    Create the next release commit on main (DRY_RUN=1 prints only)' \
	  '  help       Show this message' \
	  '' \
	  'Variables:' \
	  '  PREFIX     Installation prefix [default: ~/.local]' \
	  '  BINDIR     Binary directory [default: $$(PREFIX)/bin]' \
	  '  DESTDIR    Staging root for package builds [default: empty]' \
	  '  VERSION    Version to stamp into the binary [default: git describe]' \
	  '             (the release workflow passes VERSION from the VERSION file)'

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(PROG) ./cmd/kandor

install: build
	$(INSTALL) -d "$(DESTDIR)$(BINDIR)"
	$(INSTALL) -m 0755 "bin/$(PROG)" "$(DESTDIR)$(BINDIR)/$(PROG)"

uninstall:
	rm -f "$(DESTDIR)$(BINDIR)/$(PROG)"

lint:
	golangci-lint run ./...

test:
	go vet ./...
	go test -race -shuffle=on -count=1 ./...

check: build lint test
	@file bin/$(PROG) | grep -q 'statically linked' || \
	  { echo 'bin/$(PROG) is not statically linked' >&2; exit 1; }
	./tests/smoke.sh

changelog:
	./scripts/release.sh changelog

release:
	./scripts/release.sh release $(if $(DRY_RUN),--dry-run)
