#!/bin/bash
# Installs a real exe, updates it, and checks that a broken update is undone and a fake one is refused.
# RUN can hold a command that starts Windows programs (wine); it is empty on Windows.
set -euo pipefail
cd "$(dirname "$0")/.."
W=$(mktemp -d); PY=$(command -v python3 || command -v python); U=http://127.0.0.1:48716
export GOOS=windows GOARCH=amd64 CGO_ENABLED=0
sign() { env -u GOOS -u GOARCH go run ./tools/sign "$@"; }
read -r KEY PUB < <(sign newkey | tr -d '\r'); read -r KEY2 _ < <(sign newkey | tr -d '\r')
build() { go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=$1 -X main.publicKey=$PUB -X main.releases=http://127.0.0.1:8099" -o "$2" .; }
publish() { # version, exe, key
  mkdir -p "$W/feed/latest/download" "$W/feed/download/v$1"
  cp "$2" "$W/feed/download/v$1/VTSBillSender.exe"
  SIGNING_KEY=$3 sign "$1" "$2" "$W/feed/latest/download/update.json"; }
get() { curl -s --noproxy '*' -m 5 "$@" || true; }
expect() { # seconds, text
  for _ in $(seq "$1"); do sleep 1; [ "$(get $U/id)" = "vts-bill-sender $2" ] && { echo "ok: version $2 is running"; return; }; done
  echo "FAILED: expected version $2, got: $(get $U/id)"; [ -z "${LOGF:-}" ] || cat "$LOGF"; exit 1; }
build 0.0.1 "$W/VTSBillSender.exe"; build 0.0.2 "$W/two.exe"; go build -ldflags "-H windowsgui" -o "$W/broken.exe" ./tools/broken
mkdir -p "$W/feed"; "$PY" -m http.server 8099 --bind 127.0.0.1 --directory "$W/feed" >/dev/null 2>&1 & FEED=$!
trap 'get -X POST -H "X-VTS: 1" $U/api/stop >/dev/null; kill $FEED 2>/dev/null || true' EXIT
echo ready > "$W/feed/ready"
for i in $(seq 60); do [ "$(get http://127.0.0.1:8099/ready)" = ready ] && break; sleep 1; done
[ "$(get http://127.0.0.1:8099/ready)" = ready ] || { echo "FAILED: the test server did not start"; exit 1; }
${RUN:-} "$W/VTSBillSender.exe" --background >/dev/null 2>&1 &
expect 40 0.0.1
echo "$(get $U/health)"
ask() { get -X POST -H 'X-VTS: 1' -m 60 $U/api/update; }
publish 0.0.2 "$W/two.exe" "$KEY2"; R=$(ask); echo "fake update: $R"; grep -q 'signature is not correct' <<<"$R"
publish 0.0.2 "$W/two.exe" "$KEY"; cp "$W/broken.exe" "$W/feed/download/v0.0.2/VTSBillSender.exe"; R=$(ask); echo "swapped exe: $R"; grep -q 'damaged' <<<"$R"
expect 3 0.0.1
publish 0.0.2 "$W/two.exe" "$KEY"; echo "good update: $(ask)"; expect 60 0.0.2
sleep 3; publish 0.0.3 "$W/broken.exe" "$KEY"; echo "broken update: $(ask)"; sleep 5; expect 60 0.0.2
publish 0.0.1 "$W/VTSBillSender.exe" "$KEY"; R=$(ask); echo "older version: $R"; grep -q 'newest version' <<<"$R"
${RUN:-} "$W/VTSBillSender.exe" --background >/dev/null 2>&1 || true   # an old exe must not replace the new one
expect 5 0.0.2
echo "ALL UPDATE TESTS PASSED"
