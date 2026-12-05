.PHONY: build wasm dist release test vulncheck e2e e2e-postgres install install-skill docker clean

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/thpiron/ai-context-share/internal/version.Version=$(VERSION)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64

build: wasm
	go build -trimpath -ldflags="$(LDFLAGS)" -o bin/ ./cmd/acs ./cmd/acs-server

# Browser decryptor for the share page, embedded into acs-server.
wasm:
	GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o internal/web/wasm/decrypt.wasm ./cmd/acs-wasm
	cp "$$(go env GOROOT)/lib/wasm/wasm_exec.js" internal/web/wasm/wasm_exec.js

# Cross-compiles acs for every platform into dist/, for acs-server -dist-dir dist.
dist:
	@mkdir -p dist
	@for p in $(PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
	  echo "acs-$$os-$$arch$$ext"; \
	  CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags="$(LDFLAGS)" -o dist/acs-$$os-$$arch$$ext ./cmd/acs || exit 1; \
	done

# Release assets for GitHub, in dist/release: acs and acs-server for every
# platform, install scripts, Desktop extension, skill and SHA256SUMS.
# Usage: make release VERSION=v1.2.3
release: wasm
	@case "$(VERSION)" in v[0-9]*) ;; *) echo "set VERSION=vX.Y.Z (got $(VERSION))"; exit 1 ;; esac
	@rm -rf dist/release-bin && mkdir -p dist/release-bin
	@for p in $(PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
	  for cmd in acs acs-server; do \
	    echo "$$cmd-$$os-$$arch$$ext"; \
	    CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags="$(LDFLAGS)" -o dist/release-bin/$$cmd-$$os-$$arch$$ext ./cmd/$$cmd || exit 1; \
	  done; \
	done
	go run ./tools/release -version $(VERSION) -bin dist/release-bin -out dist/release

test:
	go test ./...

# Needs govulncheck: go install golang.org/x/vuln/cmd/govulncheck@latest
vulncheck: wasm
	govulncheck ./...
	GOOS=js GOARCH=wasm govulncheck ./cmd/acs-wasm

e2e:
	scripts/e2e.sh

# Runs store tests and the e2e suite against a throwaway Postgres container.
e2e-postgres:
	docker run -d --rm --name acs-pg-e2e -e POSTGRES_PASSWORD=test -e POSTGRES_DB=acs -p 15432:5432 postgres:17-alpine >/dev/null
	@until docker exec acs-pg-e2e pg_isready -U postgres -d acs >/dev/null 2>&1; do sleep 0.5; done; sleep 1
	ACS_TEST_PG="postgres://postgres:test@127.0.0.1:15432/acs?sslmode=disable" go test -count=1 ./internal/store/ ; \
	  rc=$$?; scripts/e2e.sh "postgres://postgres:test@127.0.0.1:15432/acs?sslmode=disable" || rc=1; \
	  docker stop acs-pg-e2e >/dev/null; exit $$rc

install:
	go install ./cmd/acs ./cmd/acs-server

install-skill:
	mkdir -p $(HOME)/.claude/skills/ai-context-share
	cp skill/ai-context-share/SKILL.md $(HOME)/.claude/skills/ai-context-share/SKILL.md

docker:
	docker build -t acs-server .

clean:
	rm -rf bin dist internal/web/wasm/decrypt.wasm internal/web/wasm/wasm_exec.js
