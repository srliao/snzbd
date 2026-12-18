# cgo flags the rapidyenc fork passes for its SIMD kernels; Go rejects them unless allowed.
export CGO_CXXFLAGS_ALLOW := '-m(popcnt|bmi2?|lzcnt|pclmul|vpclmulqdq)|-fwrapv'

export PATH := justfile_directory() + "/.tools:" + env_var('PATH')

default: check

check: gen-check fmt vet lint arch test web

fmt:
    #!/usr/bin/env bash
    set -euo pipefail
    out=$(find . -name node_modules -prune -o -name '*.go' -print | xargs gofmt -l)
    if [ -n "$out" ]; then echo "gofmt needed:"; echo "$out"; exit 1; fi

vet:
    go vet -tags realtools ./...

lint:
    golangci-lint run

arch:
    go tool go-arch-lint check --output-color=false

test:
    go test -race -tags realtools ./...

gen:
    go generate ./internal/httpapi/...

gen-check: gen
    git diff --exit-code -- internal/httpapi/openapi.gen.go

tools:
    scripts/fetch-tools.sh

# The web UI: lint, types, import rules, browser tests and generated code.
web: web-install
    cd web && pnpm exec biome ci .
    cd web && pnpm run typecheck
    cd web && pnpm run depcruise
    @! grep -rn 'import\.meta\.env' web/src --exclude-dir=config || (echo "only src/shared/config reads import.meta.env" && false)
    cd web && pnpm exec vitest run
    cd web && pnpm run gen
    git diff --exit-code -- web/src/api/generated web/src/app/route-tree.gen.ts
    test -z "$(git status --porcelain -- web/src/api/generated web/src/app/route-tree.gen.ts)"

web-install:
    cd web && pnpm install --frozen-lockfile
    cd web && pnpm exec playwright install chromium

web-build: web-install
    cd web && pnpm run build
