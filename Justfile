# cgo flags the rapidyenc fork passes for its SIMD kernels; Go rejects them unless allowed.
export CGO_CXXFLAGS_ALLOW := '-m(popcnt|bmi2?|lzcnt|pclmul|vpclmulqdq)|-fwrapv'

export PATH := justfile_directory() + "/.tools:" + env_var('PATH')

default: check

check: gen-check fmt vet lint arch test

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

# Regenerates the /api/v1 Go types from internal/httpapi/openapi.yaml.
gen:
    go generate ./internal/httpapi/...

# Fails when the committed generated code is not what the spec generates.
gen-check: gen
    git diff --exit-code -- internal/httpapi/openapi.gen.go

tools:
    scripts/fetch-tools.sh
