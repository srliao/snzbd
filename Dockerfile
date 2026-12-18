# syntax=docker/dockerfile:1
# A static linux/amd64 snzbd with the web UI embedded, plus par2cmdline-turbo,
# unrar and 7zz at the versions scripts/fetch-tools.sh pins.

FROM --platform=linux/amd64 node:26-bookworm-slim AS web
RUN npm install -g pnpm@12.29.0
WORKDIR /src
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml web/
RUN pnpm -C web install --frozen-lockfile
COPY web/ web/
RUN pnpm -C web build

FROM --platform=linux/amd64 debian:bookworm-slim AS tools
RUN apt-get update && apt-get install -y --no-install-recommends bash ca-certificates curl unzip xz-utils \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY scripts/fetch-tools.sh scripts/
RUN scripts/fetch-tools.sh

FROM --platform=linux/amd64 golang:1.27-bookworm AS build
RUN apt-get update && apt-get install -y --no-install-recommends g++ && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist web/dist
ARG VERSION=dev
ENV CGO_ENABLED=1 \
    CGO_CXXFLAGS_ALLOW='-m(popcnt|bmi2?|lzcnt|pclmul|vpclmulqdq)|-fwrapv'
RUN go build -trimpath -tags netgo,osusergo \
      -ldflags "-s -w -X main.version=${VERSION} -linkmode external -extldflags -static" \
      -o /out/snzbd ./cmd/snzbd \
    && test -f web/dist/index.html

# cc keeps glibc and libstdc++ for unrar and 7zz, which rarlab and 7-Zip
# ship dynamically linked.
FROM gcr.io/distroless/cc-debian12
COPY --from=tools /src/.tools/par2 /src/.tools/unrar /src/.tools/7zz /usr/local/bin/
COPY --from=build /out/snzbd /usr/local/bin/snzbd
USER 105000:105000
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/snzbd"]
