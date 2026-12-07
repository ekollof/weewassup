#!/usr/bin/env bash
# Build both halves and exercise the daemon protocol in mock mode.
set -euo pipefail

cd "$(dirname "$0")/.."

make >/dev/null

tmp="$(mktemp -d "${TMPDIR:-/tmp}/weewassup-test.XXXXXX")"
pid=""
cleanup() {
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
        kill "$pid" 2>/dev/null || true
        wait "$pid" 2>/dev/null || true
    fi
    rm -rf "$tmp"
}
trap cleanup EXIT

./daemon/weewassupd --mock \
    --socket "$tmp/weewassup.sock" \
    --state-dir "$tmp/state" \
    --log "$tmp/daemon.log" &
pid=$!

for _ in $(seq 1 50); do
    [[ -S "$tmp/weewassup.sock" ]] && break
    sleep 0.1
done
[[ -S "$tmp/weewassup.sock" ]] || {
    echo "FAIL: daemon socket was not created"
    cat "$tmp/daemon.log"
    exit 1
}

mode="$(stat -c '%a' "$tmp/weewassup.sock")"
[[ "$mode" == "600" ]] || {
    echo "FAIL: socket mode is $mode, expected 600"
    exit 1
}

python3 tests/mock_client.py "$tmp/weewassup.sock"
wait "$pid" 2>/dev/null || true
pid=""

(cd daemon && go test ./...)

echo "all tests passed"
