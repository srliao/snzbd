#!/bin/bash
# Captures SABnzbd 5.2 replies to the requests Sonarr's SabnzbdProxy sends.
# Usage: PY=<python with SABnzbd deps> capture.sh <sab base url> <fakenntp data dir> <out dir> <fakenntp port> <sab run root> <sab source dir>
# SABnzbd runs with download_dir <run root>/incomplete, complete_dir <run root>/complete and config <run root>/cfg.
set -euo pipefail
S=$1/api; D=$2; O=$3; P=$4; RUN=$5; SRC=$6; K=apikey; PY=${PY:-python3}
mkdir -p "$O"
# cap NAME METHOD QUERY [curl args...]: writes an envelope with status, content type and body.
cap() {
  local name=$1 method=$2 query=$3; shift 3
  local tmp; tmp=$(mktemp)
  local meta; meta=$(curl -s -o "$tmp" -w '%{http_code} %{content_type}' -X "$method" "$S?$query" "$@")
  "$PY" -I - "$tmp" "$method" "$query" "$meta" > "$O/$name.json" <<'PY'
import json, sys
body_path, method, query, meta = sys.argv[1:5]
code, ctype = meta.split(" ", 1)
raw = open(body_path).read()
try:
    body = json.loads(raw)
except ValueError:
    body = raw
json.dump({"method": method, "query": query, "status": int(code), "content_type": ctype, "body": body}, sys.stdout, indent=2, sort_keys=True)
print()
PY
  rm -f "$tmp"
  echo "captured $name"
}
q() { curl -sf "$S?$1&apikey=$K&output=json" > /dev/null; }

q 'mode=set_config&section=categories&name=tv&dir=tv&priority=-100&pp=3'
q 'mode=set_config&section=categories&name=movies&dir=movies&priority=-100&pp=3'
q 'mode=set_config&section=misc&keyword=history_retention_option&value=all'
q "mode=set_config&section=servers&name=fake&displayname=fake&host=127.0.0.1&port=$P&ssl=1&ssl_verify=0&connections=4&enable=1"
q 'mode=pause'

cap version GET "mode=version&apikey=$K&output=json"
cap api_key_required GET "mode=get_config&output=json"
cap api_key_incorrect GET "mode=get_config&apikey=wrong&output=json"
cap get_config GET "mode=get_config&apikey=$K&output=json"
cap fullstatus GET "mode=fullstatus&skip_dashboard=1&apikey=$K&output=json"

cap addfile POST "mode=addfile&cat=tv&priority=-100&apikey=$K&output=json" \
  -F "name=@$D/Show.S01E01.1080p.WEB.mkv.nzb;filename=Show.S01E01.1080p.WEB.nzb;type=application/x-nzb"
printf 'not an nzb' > "$O/.bad.nzb"
cap addfile_invalid POST "mode=addfile&cat=tv&priority=-100&apikey=$K&output=json" \
  -F "name=@$O/.bad.nzb;filename=Bad.Release.nzb;type=application/x-nzb"
rm -f "$O/.bad.nzb"
curl -sf -X POST "$S?mode=addfile&cat=movies&priority=1&nzbname=Movie.2024.Renamed&apikey=$K&output=json" \
  -F "name=@$D/Movie.2024.1080p.mkv.nzb;filename=Movie.2024.1080p.nzb;type=application/x-nzb" > /dev/null
sed 's/<segment\([^>]*\)>\([^<]*\)</<segment\1>missing-\2</' "$D/Movie.2024.1080p.mkv.nzb" > "$O/.missing.nzb"
curl -sf -X POST "$S?mode=addfile&cat=tv&priority=-100&apikey=$K&output=json" \
  -F "name=@$O/.missing.nzb;filename=Show.S01E02.Missing.nzb;type=application/x-nzb" > /dev/null
rm -f "$O/.missing.nzb"
sleep 2
cap queue GET "mode=queue&start=0&limit=0&category=tv&apikey=$K&output=json"
cap queue_all GET "mode=queue&start=0&limit=0&apikey=$K&output=json"

q 'mode=resume'
for _ in $(seq 1 120); do
  n=$(curl -s "$S?mode=queue&apikey=$K&output=json" | "$PY" -I -c 'import json,sys; print(json.load(sys.stdin)["queue"]["noofslots_total"])')
  [ "$n" = 0 ] && break
  sleep 1
done
sleep 3
cap history GET "mode=history&start=0&limit=30&category=tv&apikey=$K&output=json"
cap history_all GET "mode=history&start=0&limit=30&apikey=$K&output=json"

q 'mode=pause'
id=$(curl -sf -X POST "$S?mode=addfile&cat=tv&priority=-100&apikey=$K&output=json" \
  -F "name=@$D/Show.S01E01.1080p.WEB.mkv.nzb;filename=Show.S01E03.nzb;type=application/x-nzb" | "$PY" -I -c 'import json,sys; print(json.load(sys.stdin)["nzo_ids"][0])')
cap queue_delete GET "mode=queue&name=delete&del_files=1&value=$id&apikey=$K&output=json"

hid=$(curl -s "$S?mode=history&apikey=$K&output=json" | "$PY" -I -c 'import json,sys; print(json.load(sys.stdin)["history"]["slots"][0]["nzo_id"])')
cap history_delete GET "mode=history&name=delete&del_files=1&value=$hid&archive=1&apikey=$K&output=json"
q 'mode=resume'

# Replace host-specific paths so the goldens are stable.
for f in "$O"/*.json; do
  sed -i '' -e "s#$RUN/complete#/data/complete#g" \
    -e "s#$RUN/incomplete#/data/incomplete#g" \
    -e "s#$RUN/cfg#/config#g" \
    -e "s#$SRC#/app#g" "$f"
done
