# make            build ./repo-package
# make check      check formatting, vet and run all tests
# make install    install into $(PREFIX)/bin, with the man pages (run make first, then
#                 sudo make install)
# make dist       build release archives and checksums in dist/release/
# make clean      remove what make built

GO      ?= go
PREFIX  ?= /usr/local
DESTDIR ?=
# OpenBSD has its man pages elsewhere.
MANDIR  ?= $(PREFIX)/$(if $(filter OpenBSD,$(shell uname -s)),man,share/man)

VERSION := $(shell sed -n 's/^const version = "\(.*\)"$$/\1/p' version.go)
DOCS    := repo-package.1 repo-package.5 README.md config.example.toml
SOURCES := go.mod go.sum $(wildcard *.go internal/*/*.go)
PLATFORMS := linux_amd64 linux_arm64 freebsd_amd64 openbsd_amd64 darwin_amd64 darwin_arm64
DIST    := $(PLATFORMS:%=dist/release/repo-package_$(VERSION)_%.tar.gz)
# A static binary, without paths of the machine that built it.
BUILD   := CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w"

.PHONY: all build check test vet fmt install uninstall dist version clean

all: build

build: repo-package

# A real file target, so that "sudo make install" does not build as root.
repo-package: $(SOURCES)
	$(BUILD) -o $@ .

check: vet test

test:
	$(GO) test ./...

vet:
	@files=$$(gofmt -l .) || exit 1; \
	if [ -n "$$files" ]; then echo "run make fmt; badly formatted:" $$files; exit 1; fi
	$(GO) vet ./...

fmt:
	gofmt -w .

install: repo-package
	install -d "$(DESTDIR)$(PREFIX)/bin"
	install -m 755 repo-package "$(DESTDIR)$(PREFIX)/bin/repo-package"
	install -d "$(DESTDIR)$(MANDIR)/man1" "$(DESTDIR)$(MANDIR)/man5"
	install -m 644 repo-package.1 "$(DESTDIR)$(MANDIR)/man1/repo-package.1"
	install -m 644 repo-package.5 "$(DESTDIR)$(MANDIR)/man5/repo-package.5"

uninstall:
	rm -f "$(DESTDIR)$(PREFIX)/bin/repo-package" \
		"$(DESTDIR)$(MANDIR)/man1/repo-package.1" "$(DESTDIR)$(MANDIR)/man5/repo-package.5"

# The file names follow the pattern repo-package itself looks for. dist/release
# holds only files to publish: the release workflow uploads everything in it.
dist: $(DIST)
	cd dist/release && sha256sum $(notdir $(DIST)) > repo-package_$(VERSION)_checksums.txt

dist/release/repo-package_$(VERSION)_%.tar.gz: $(SOURCES) $(DOCS)
	mkdir -p dist/release dist/build/$*
	GOOS=$(word 1,$(subst _, ,$*)) GOARCH=$(word 2,$(subst _, ,$*)) $(BUILD) -o dist/build/$*/repo-package .
	cp $(DOCS) dist/build/$*/
	tar -C dist/build/$* -czf $@ repo-package $(DOCS)

version:
	@echo $(VERSION)

clean:
	rm -rf repo-package dist
