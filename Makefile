# ktrapp. `make install` puts it in ~/.local/bin; no root needed.
# For every user of the machine: make build && sudo install bin/ktrapp /usr/local/bin/

PREFIX  ?= $(HOME)/.local
BINDIR  := $(PREFIX)/bin
VERSION ?= $(shell git describe --always --dirty 2>/dev/null || echo dev)

.PHONY: build install uninstall test

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/ktrapp .

# Copied next to the old one and renamed over it, so it works while ktrapp is
# running and never leaves half a binary behind.
install: build
	install -d "$(BINDIR)"
	install -m 755 bin/ktrapp "$(BINDIR)/.ktrapp.new"
	mv -f "$(BINDIR)/.ktrapp.new" "$(BINDIR)/ktrapp"
	@echo "installed $(BINDIR)/ktrapp"
	@case ":$$PATH:" in *":$(BINDIR):"*) ;; \
		*) echo "$(BINDIR) is not on your PATH; add to your shell profile: export PATH=\"$(BINDIR):\$$PATH\"" ;; esac

# Leaves ~/.ktrapp alone: that is your configuration.
uninstall:
	rm -f "$(BINDIR)/ktrapp"

test:
	go vet ./...
	go test -race ./...
