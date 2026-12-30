# make            build ./repo-package
# make check      check formatting, vet and run all tests
# make install    install into $(PREFIX)/bin (run make first, then sudo make install)
# make dist       build release archives and checksums in dist/
# make clean      remove what make built

GO      ?= go
PREFIX  ?= /usr/local
DESTDIR ?=

VERSION := $(shell sed -n 's/^const version = "\(.*\)"$$/\1/p' version.go)
SOURCES := go.mod go.sum $(wildcard *.go internal/*/*.go)
ARCHES  := amd64 arm64
DIST    := $(ARCHES:%=dist/repo-package_$(VERSION)_linux_%.tar.gz)
# A static binary, without paths of the machine that built it.
BUILD   := CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w"

.PHONY: all build check test vet fmt install uninstall dist clean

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

uninstall:
	rm -f "$(DESTDIR)$(PREFIX)/bin/repo-package"

# The file names follow the pattern repo-package itself looks for.
dist: $(DIST)
	cd dist && sha256sum $(notdir $(DIST)) > repo-package_$(VERSION)_checksums.txt

dist/repo-package_$(VERSION)_linux_%.tar.gz: $(SOURCES) README.md config.example.toml
	mkdir -p dist/linux-$*
	GOOS=linux GOARCH=$* $(BUILD) -o dist/linux-$*/repo-package .
	cp README.md config.example.toml dist/linux-$*/
	tar -C dist/linux-$* -czf $@ repo-package README.md config.example.toml

clean:
	rm -rf repo-package dist
