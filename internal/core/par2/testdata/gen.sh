#!/usr/bin/env bash
# Regenerates the par2 fixtures. Usage: PAR2=/path/to/par2 ./gen.sh
# Data comes from AES-CTR over zeros with a fixed key per file, so it is the same on every run.
set -euo pipefail
cd "$(dirname "$0")"
: "${PAR2:?set PAR2 to a par2cmdline-turbo binary}"

data() { # name bytes key
	{ openssl enc -aes-128-ctr -K "$3" -iv 00000000000000000000000000000000 -in /dev/zero 2>/dev/null || true; } | head -c "$2" >"$1"
}

rm -rf set1 set2 obfuscated
mkdir set1 set2 obfuscated

data set1/show.s01e01.mkv 100000 01010101010101010101010101010101
data set1/show.s01e01.nfo 1000 02020202020202020202020202020202
(cd set1 && "$PAR2" create -q -q -s4096 -c15 show.s01e01.par2 show.s01e01.mkv show.s01e01.nfo)

data set2/show.s01e02.mkv 60000 03030303030303030303030303030303
(cd set2 && "$PAR2" create -q -q -s4096 -c5 show.s01e02.par2 show.s01e02.mkv)

cp set2/show.s01e02.par2 obfuscated/5d41402abc4b2a76
cp set2/show.s01e02.mkv obfuscated/7d793037a0760186
for v in set2/show.s01e02.vol*.par2; do
	cp "$v" "obfuscated/$(basename "$v" | md5 -q | head -c 16)"
done
