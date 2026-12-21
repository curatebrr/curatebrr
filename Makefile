VERSION ?= dev
COMMIT = $(if $(wildcard .git),$(shell git rev-parse --short HEAD 2>/dev/null || echo unknown),unknown)
DATE := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
BUILDINFO := github.com/curatebrr/curatebrr/internal/buildinfo
LDFLAGS := -s -w -X $(BUILDINFO).Version=$(VERSION) -X $(BUILDINFO).Commit=$(COMMIT) -X $(BUILDINFO).Date=$(DATE)

export CGO_ENABLED := 0

.PHONY: build frontend dev test lint lint-baseline hooks

frontend:
	pnpm --dir web install --frozen-lockfile
	pnpm --dir web build

build: frontend
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/curatebrr ./cmd/curatebrr

dev: build
	@bin/curatebrr serve & backend=$$!; trap 'kill $$backend; wait $$backend' EXIT INT TERM; pnpm --dir web dev

test: frontend
	bash .github/scripts/test-scratch.sh go test ./...
	pnpm --dir web test

lint: frontend
	bash .github/scripts/lint.sh

lint-baseline: frontend
	bash .github/scripts/lint-baseline.sh
	node .github/scripts/count-comments.mjs

hooks:
	git config core.hooksPath .githooks
