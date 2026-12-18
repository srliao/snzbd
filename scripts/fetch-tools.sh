#!/usr/bin/env bash
# Installs pinned par2, unrar, rar and 7zz into .tools/ for the current platform.
# rar is only used by tests to build encrypted and multi-volume fixtures.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
dest="$root/.tools"

case "$(uname -s)-$(uname -m)" in
  Darwin-arm64) plat=darwin-arm64 ;;
  Linux-x86_64) plat=linux-amd64 ;;
  *) echo "fetch-tools: unsupported platform $(uname -s)-$(uname -m)" >&2; exit 1 ;;
esac

# name|platform|url|sha256|binaries to keep (archive paths)
pins='
par2|darwin-arm64|https://github.com/animetosho/par2cmdline-turbo/releases/download/v1.5.0/par2cmdline-turbo-1.5.0-macos-arm64.zip|d016436356ef706c50ad5a4ee6316eef8138ab8d8177732ab97b9c2ad95b0990|par2
par2|linux-amd64|https://github.com/animetosho/par2cmdline-turbo/releases/download/v1.5.0/par2cmdline-turbo-1.5.0-linux-amd64.zip|5a9f64386813456693c2ea1fb7649436fe7544bbdf97fd73b3483dfcc8aca464|par2
rar|darwin-arm64|https://www.rarlab.com/rar/rarmacos-arm64-730.tar.gz|c13cb0b0c28c20c2665183641cb98e603208f4ed0bce25eadaffa757ef4c2a49|rar/unrar rar/rar
rar|linux-amd64|https://www.rarlab.com/rar/rarlinux-x64-730.tar.gz|34831e28e6171ec02c2c099d84062740160835db0b81c9a4935d472163bfa3da|rar/unrar rar/rar
7zz|darwin-arm64|https://github.com/ip7z/7zip/releases/download/26.06/7z2606-mac.tar.xz|b6f17920b4240940461dac8ef4009891881ac44d2a5ead625ede2ec8472185dd|7zz
7zz|linux-amd64|https://github.com/ip7z/7zip/releases/download/26.06/7z2606-linux-x64.tar.xz|2b539cf067b2ad48e1baa5093dbaa8818b73542d1222a0ffde9dc5f2922ea62e|7zz
'

sha256() {
  if command -v sha256sum >/dev/null; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

mkdir -p "$dest"
echo "$pins" | while IFS='|' read -r name p url sum bins; do
  [ "$p" = "$plat" ] || continue
  stamp="$dest/.$name.sha256"
  if [ -f "$stamp" ] && [ "$(cat "$stamp")" = "$sum" ]; then
    echo "fetch-tools: $name up to date"
    continue
  fi
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  mkdir "$work/dl" "$work/x"
  file="$work/dl/$(basename "$url")"
  curl -fsSL --retry 3 -o "$file" "$url"
  got=$(sha256 "$file")
  if [ "$got" != "$sum" ]; then
    echo "fetch-tools: $name sha256 mismatch: got $got, want $sum" >&2
    exit 1
  fi
  # shellcheck disable=SC2086
  case "$file" in
    *.zip) unzip -q -o "$file" $bins -d "$work/x" ;;
    *) tar -xf "$file" -C "$work/x" $bins ;;
  esac
  for b in $bins; do install -m 0755 "$work/x/$b" "$dest/$(basename "$b")"; done
  echo "$sum" >"$stamp"
  rm -rf "$work"
  trap - EXIT
  echo "fetch-tools: installed $name ($bins)"
done
