# cgo flags the rapidyenc fork passes for its SIMD kernels; Go rejects them unless allowed.
export CGO_CXXFLAGS_ALLOW := '-m(bmi2?|lzcnt|popcnt|pclmul|vpclmulqdq|avx.*|sse.*)'

# Pinned par2, unrar, rar and 7zz from scripts/fetch-tools.sh; the realtools tests need them.
export PATH := justfile_directory() + "/.tools:" + env_var('PATH')

default: check

check: fmt vet lint arch test

fmt:
    #!/usr/bin/env bash
    set -euo pipefail
    out=$(gofmt -l .)
    if [ -n "$out" ]; then echo "gofmt needed:"; echo "$out"; exit 1; fi

vet:
    go vet -tags realtools ./...

lint:
    golangci-lint run

arch:
    go tool go-arch-lint check --output-color=false

test:
    go test -race -tags realtools ./...

tools:
    scripts/fetch-tools.sh
