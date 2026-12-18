# snzbd
Simple NZB daemon: a lean Usenet downloader for Sonarr/Radarr

## Development

`just check` is the whole CI. Run it before every push. It needs Go 1.27, `just` and `golangci-lint` on `PATH`. go-arch-lint is pinned in `go.mod` and runs through `go tool`.

It runs `gofmt -l`, `go vet`, `golangci-lint run`, `go tool go-arch-lint check` and `go test -race ./...`. Each step is also its own recipe, for example `just arch`. A new package needs a component and its allowed imports in `.go-arch-lint.yml`, or `just arch` fails.

## License

snzbd is released under the [MIT License](LICENSE).

The container image also ships third-party software under its own licenses, notably [par2cmdline-turbo](https://github.com/animetosho/par2cmdline-turbo) (GPL-2.0-or-later), [7-Zip](https://www.7-zip.org/license.txt) (LGPL-2.1-or-later with BSD parts and the unRAR restriction) and RARLAB [unrar](https://www.rarlab.com/) (freeware). The UI components in `web/src/shared/ui` are adapted from [shadcn/ui](https://github.com/shadcn-ui/ui) (MIT).
