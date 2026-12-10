# weewassup

WhatsApp for WeeChat: native C plugin (`weewassup.so`, `/cwassup`) plus a Go
sidecar (`weewassupd`) using whatsmeow. WhatsApp has no bot API; never attempt
to implement the protocol in C.

## Build / test

```sh
make            # C plugin + Go daemon
make install    # ~/.local/share/weechat/plugins + ~/.local/bin
make test       # mock daemon protocol + go test
```

Dependencies: WeeChat 4.x headers, json-c, pkg-config, Go 1.26+.

## Architecture

```
weewassup.c     plugin init, config, /cwassup, JSON event dispatch
wassup_ipc.c    unix socket (0600), line framing, daemon spawn/double-fork
wassup_chat.c   chat model, buffers, history, read receipts
wassup_preview.c /icat previews, ffmpeg frames, xdg-open tags
daemon/         whatsmeow client, SQLite session + local history, media, protocol
```

- One JSON object per line in both directions. Requests have `id` + `cmd`;
  replies echo both. Events have `event`.
- The daemon is independent of the plugin: unloading the plugin leaves it
  running so messages keep arriving. `/cwassup quit` stops it.
- State: `$XDG_DATA_HOME/weewassup/{store.db,history.db}`.
  Socket: `$XDG_RUNTIME_DIR/weewassup/weewassup.sock` unless configured.
- `store.db` is whatsmeow's Signal/device store. Do not share it between
  daemons; two connections with the same keys get `StreamReplaced`.
- `history.db` is fed by live events and `events.HistorySync`. WhatsApp does
  not expose arbitrary cloud history; do not promise backfill.
- Non-trivial messages keep their serialized `waE2E.Message` in
  `messages.raw_message` (capped at 256 KiB) so parser improvements can be
  applied offline with `/cwassup reparse`. Never send raw bytes to the plugin.

## Safety

- Never log session keys, QR refs or phone numbers at info level.
- Socket must stay `0600`; reject/ignore other users' connections.
- Remote text is untrusted: `wassup_clean_text()` strips control bytes
  (including WeeChat color `\x19`), repairs invalid UTF-8 and newlines before
  printing.
- Never truncate UTF-8 by byte count without `wassup_utf8_trim()`; use
  `wassup_utf8_fix()` on remote names before handing them to WeeChat.
- Do not create buffers for every historical chat on connect unless
  `look.create_buffers` is on; history must still load only on focus.
- Chats with no messages are not given buffers. Buffers idle longer than
  `look.hide_after_days` are hidden; live messages and `/cwassup open` unhide.
- History and chat events are served from SQLite; do not turn them into
  network requests per buffer. `/cwassup resync` is the explicit exception:
  it sends one on-demand history request and waits for the sync event.
- History-sync group messages sometimes omit the participant. Use
  `WebMessageInfo.Participant` when `MessageKey.Participant` is empty; batch
  inserts repair `sender`/`sender_name` on duplicate IDs.
- Group name resolution (`GetGroupInfo`) is on-demand and cached; keep it
  that way.

## Live testing

`../weeslack-c/tools/weechat-cmd.sh` works with the running WeeChat debug
socket. Mock mode requires no phone:

```sh
./daemon/weewassupd --mock --socket /tmp/wa.sock --state-dir /tmp/wa-state &
# in WeeChat:
/set weewassup.daemon.socket /tmp/wa.sock
/set weewassup.daemon.state_dir /tmp/wa-state
/plugin unload weewassup
/plugin load weewassup
/cwassup connect
/cwassup open Alice
```

Do not `pkill -f 'weewassupd --mock'` from an agent shell: the pattern matches
the shell itself. Use `pkill -f '[w]eewassupd --mock'`.

Unload then wait before loading again; WeeChat rejects an immediate reload
with "a plugin with same name already exists" until buffers are gone.

**Never run `make install` while WeeChat has the plugin loaded.** The
overwritten `.so` leaves a deleted mapping and WeeChat can abort on unload.
The Makefile refuses while `weechat` is running unless `FORCE=1`; the safe
order is `/plugin unload weewassup`, `make install`, `/plugin load weewassup`.

## Media

Incoming media is downloaded by the daemon into
`state_dir/media/<safe-jid>/<safe-id>.<ext>` (0600, cap 100 MiB) and announced
with a `media` event. Uploads take a local absolute path and are sent with
`whatsmeow.Upload`. Ordinary history-sync media keeps metadata but is not
downloaded eagerly: after a buffer's history loads, the plugin may request
`downloadmedia` (bounded to the newest missing images/videos, videos
≤32 MiB) which downloads from the stored raw protobufs and previews at the
buffer end; failures stay silent. During explicit `/cwassup resync`, media
from that chat's returned messages is downloaded while its keys are in
memory; keys are never persisted outside `raw_message`.

`wassup_preview.c` is adapted from `weeslack-c/slack_event.c`:

- `/icat` availability is probed, never assumed.
- Preview commands run through a 50 ms queue so Python is not re-entered from
  a nested handler.
- Videos get `<video>.frame-<mtime>-<size>.png` via ffmpeg; clicking the frame
  resolves back to the video.
- File tags use the `weeslack_file_<hex(realpath)>` prefix so the vendored
  patched `icat.py` and the mouse handler agree.
- `wassup_preview_shutdown()` must run before buffers are closed on unload.

Do not call `/icat` or `xdg-open` directly from a message handler; queue it.
Do not add preview code for media without a real downloaded path.

## Style

C11, `-Wall -Wextra -Werror -pedantic`, `snprintf`, `calloc`, no
`strcpy`/`sprintf`. Go: gofmt, no CGO. Keep commits small; terse imperative
subject, explain rate-limit or protocol tradeoffs in the body.
