# snzbd
Simple NZB daemon: a lean Usenet downloader for Sonarr/Radarr

## Development

`just check` is the whole CI. Run it before every push. It needs Go 1.27, `just` and `golangci-lint` on `PATH`. go-arch-lint is pinned in `go.mod` and runs through `go tool`.

It runs `gofmt -l`, `go vet`, `golangci-lint run`, `go tool go-arch-lint check` and `go test -race ./...`. Each step is also its own recipe, for example `just arch`. A new package needs a component and its allowed imports in `.go-arch-lint.yml`, or `just arch` fails.
