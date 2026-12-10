#!/usr/bin/env bash
# Headless WeeChat completion test against the mock daemon.
# Verifies subcommand, fixed-option, chat/JID, filename-independent and
# weemoji shortcode completion, including message-input shortcodes.
set -euo pipefail

cd "$(dirname "$0")/.."

command -v weechat-headless >/dev/null || {
    echo "SKIP: weechat-headless not found"
    exit 0
}

make >/dev/null

tmp="$(mktemp -d "${TMPDIR:-/tmp}/weewassup-completion.XXXXXX")"
pid=""
cleanup() {
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
        kill "$pid" 2>/dev/null || true
        wait "$pid" 2>/dev/null || true
    fi
    rm -rf "$tmp"
}
trap cleanup EXIT

mkdir -p "$tmp/data/plugins" "$tmp/state"
cp weewassup.so "$tmp/data/plugins/"
# Minimal fictional weemoji table; never use a real profile/contact name.
cat > "$tmp/data/weemoji.json" <<'JSON'
{
  "smile": {"unicode": "😄"},
  "headphones": {"unicode": "🎧"},
  "heart": {"unicode": "❤️"}
}
JSON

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

export WEEWASSUP_COMPLETION_RESULT="$tmp/result.txt"
timeout 60 weechat-headless -d "$tmp/data" \
    -r '/set weewassup.daemon.auto_connect off' \
    -r '/set weewassup.daemon.auto_start off' \
    -r "/set weewassup.daemon.socket $tmp/weewassup.sock" \
    -r "/set weewassup.daemon.state_dir $tmp/state" \
    -r '/wait 1 /cwassup connect' \
    -r '/wait 3 /cwassup open Alice' \
    -r "/wait 4 /python load $(pwd)/tests/completion_test.py" \
    -r '/wait 9 /quit' >"$tmp/weechat.log" 2>&1 || true

cat "$tmp/result.txt" 2>/dev/null || {
    echo "FAIL: completion test produced no result"
    tail -30 "$tmp/weechat.log"
    exit 1
}
grep -q "^FAIL" "$tmp/result.txt" && {
    echo "FAIL: completion test"
    exit 1
}
grep -q "failures=0" "$tmp/result.txt" || {
    echo "FAIL: completion test did not report success"
    exit 1
}
echo "completion test: ok"
