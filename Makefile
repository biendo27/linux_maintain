PREFIX ?= $(HOME)/.local
BINDIR ?= $(PREFIX)/bin

.PHONY: build test install
build:
	go build -trimpath -o bin/maintain ./cmd/maintain

test:
	go vet ./...
	go test -race ./...
	bash -n scripts/install-antigravity.sh
	@for source in scripts/update-scrcpy.zsh functions/update/maintain functions/update/update-all; do zsh -fn "$$source" || exit 1; done

install: build
	install -d "$(BINDIR)"
	@if test -e "$(BINDIR)/update-all" || test -L "$(BINDIR)/update-all"; then \
		test "$$(readlink "$(BINDIR)/update-all")" = maintain || { echo 'Refusing to replace an unrelated update-all' >&2; exit 1; }; \
	fi
	@set -eu; tmp=$$(mktemp "$(BINDIR)/.maintain.XXXXXXXX"); \
	trap 'unlink "$$tmp" 2>/dev/null || true' EXIT; \
	install -m 0755 bin/maintain "$$tmp"; \
	mv -T "$$tmp" "$(BINDIR)/maintain"; \
	if test ! -L "$(BINDIR)/update-all"; then ln -s maintain "$(BINDIR)/update-all"; fi
