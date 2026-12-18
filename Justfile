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
    go vet -tags realtools,e2e ./...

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

# The built binary against cmd/fakenntp and the real tools (build tag e2e),
# through the SABnzbd API and then through the UI in Chromium.
e2e: tools web-build && e2e-web
    go test -tags e2e -count=1 -timeout 30m -v ./e2e/

# Playwright specs in web/e2e; each test starts its own snzbd and fakenntp.
e2e-web: tools web-build
    #!/usr/bin/env bash
    set -euo pipefail
    bin=$(mktemp -d)
    trap 'rm -rf "$bin"' EXIT
    go build -tags e2e -o "$bin/snzbd" ./cmd/snzbd
    go build -o "$bin/fakenntp" ./cmd/fakenntp
    cd web && SNZBD_E2E_BIN="$bin" pnpm exec playwright test

# The 5 GiB download perf box: fails below 310 MB/s or above 300 MiB RSS.
e2e-perf: tools
    go test -tags e2e -count=1 -timeout 30m -v -run TestPerf ./e2e/ -perf
