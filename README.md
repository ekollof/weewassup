# weewassup

WhatsApp support for [WeeChat](https://weechat.org/), split into a native C
plugin (`weewassup.so`, command `/cwassup`) and a Go sidecar
(`weewassupd`) built on [whatsmeow](https://github.com/tulir/whatsmeow).

WhatsApp has no bot API for personal accounts. The multi-device protocol
(Noise handshake, Signal ratchets, protobuf, media keys) is implemented by
whatsmeow; the C plugin only owns WeeChat buffers, commands and the local
JSON protocol. That keeps the plugin small and the protocol layer
maintainable.

**Status:** text MVP. Pairing (QR and phone code), live messages, sending,
receipts, contact/group names, initial history sync and local history are
implemented. Media, reactions, edits, typing and presence are not yet.

> **Note:** This project was developed with AI assistance. It is an
> unofficial client; use it at your own risk (WhatsApp can restrict or ban
> linked-device sessions that behave unusually).

## Architecture

```
WeeChat
  weewassup.so  C plugin   /cwassup, buffers, nick/prefix rendering
       │
       │  line-delimited JSON over a 0600 unix socket
       ▼
  weewassupd    Go daemon  whatsmeow client, Signal session, SQLite stores
       │
       ▼
  WhatsApp Web / multi-device servers
```

The daemon keeps running when the plugin is unloaded, so messages continue
to be stored. Use `/cwassup quit` to stop it.

## Build

Dependencies:

- WeeChat development headers (`weechat-dev` / `weechat-devel`), 4.x
- json-c, pkg-config
- Go 1.26+ (pure-Go SQLite via `modernc.org/sqlite`; no CGO)

```sh
make            # weewassup.so + daemon/weewassupd
make install    # ~/.local/share/weechat/plugins + ~/.local/bin
make test       # mock daemon integration test
```

Startup:

```sh
/plugin load weewassup
/cwassup connect
```

`make install` as root installs to `/usr/local/lib/weechat` and
`/usr/local/bin`. If the daemon lives somewhere else, set
`weewassup.daemon.path`.

## Pairing

QR (default):

```text
/cwassup connect
```

A QR code is printed in `weewassup.server.default`. Scan it with
**WhatsApp → Linked devices → Link a device**. Codes refresh automatically.

Phone pairing code:

```text
/cwassup pair 15551234567
```

Use the international number without `+`, spaces or dashes (this is a
privacy/rate-limit sensitive operation; don't retry in a loop).

The session is stored in `~/.local/share/weewassup/`:

| File | Purpose |
|------|---------|
| `store.db` | whatsmeow device/Signal session state |
| `history.db` | locally captured messages and chat metadata |

Logout / unlink:

```text
/cwassup logout -yes
```

## Commands

| Command | Purpose |
|---------|---------|
| `/cwassup connect` | Start the daemon if needed and connect |
| `/cwassup reconnect` | Reconnect the websocket |
| `/cwassup disconnect` | Drop the websocket, keep the paired session |
| `/cwassup logout -yes` | Unlink the device and delete the local session |
| `/cwassup pair <phone>` | Pair with a phone number instead of a QR code |
| `/cwassup status` | Connection, account and local database counts |
| `/cwassup chats` | List known chats |
| `/cwassup open <name\|jid\|phone>` | Open a chat or start a DM |
| `/cwassup history [count]` | Load local history into the current chat |
| `/cwassup send <text>` | Send text to the current chat |
| `/cwassup read` | Mark the current chat read |
| `/cwassup quit` | Stop `weewassupd` |
| `/cwassup debug` | Toggle raw JSON traffic logging |
| `/cwassup version` | Plugin and daemon versions |

Typing in a WhatsApp chat buffer sends a message (no prefix needed).

Buffers:

- server: `weewassup.server.default`
- chat: `weewassup.default.<name>`

Local variables: `type`, `server`, `channel`, `wassup_jid`, `wassup_kind`,
`wassup_account`.

## Configuration (`weewassup.conf`)

| Option | Default | Meaning |
|--------|---------|---------|
| `daemon.path` | `weewassupd` | Daemon binary; `~` expanded |
| `daemon.socket` | XDG runtime | Unix socket path |
| `daemon.state_dir` | `$XDG_DATA_HOME/weewassup` | Session + history location |
| `daemon.auto_start` | on | Spawn the daemon when connecting |
| `daemon.auto_connect` | on | Connect on plugin load (respects `weechat -a`) |
| `look.history_count` | 100 | Messages loaded on first focus |
| `look.read_on_focus` | on | Send read receipts when focusing a chat |
| `look.debug` | off | Log raw JSON in the server buffer |
| `look.color_nick` | cyan | Other users' nick color |
| `look.color_self` | green | Own nick color |

## History behaviour

WhatsApp does not let a linked device download arbitrary old cloud history.
The daemon therefore:

1. captures the initial **history sync** blobs the phone sends after pairing,
2. stores every live message, including your own sent messages,
3. serves `/cwassup history` and first-focus history from `history.db`.

History sync is bounded by what the phone chooses to send. Messages from
before pairing may be incomplete. There is no API to page backwards through
WhatsApp's cloud archive.

## Media previews (not in the MVP)

The rendering half of `weeslack-c`'s preview code is reusable: the
weechat-icat invocation (`/icat -print_immediately -quiet -columns 40 ...`),
image dimension probing, and first-frame video thumbnails via ffmpeg are
independent of Slack. The missing half is protocol work: the daemon must
download and decrypt media with whatsmeow (`client.Download`) and hand the
plugin an absolute local path. Once that exists, `wassup_preview.c` can be
lifted from `slack_event.c` almost verbatim.

Until then, non-text messages are summarised: `[image]`, `[video]`,
`[voice message]`, `[document: name]`, `[sticker]`, `[location]`, etc.

## Daemon protocol

One JSON object per line in each direction, over a Unix stream socket.
Requests carry an `id`; replies echo `id` and `cmd`.

```json
{"id":1,"cmd":"login"}
{"id":2,"cmd":"send","chat":"15551230001@s.whatsapp.net","text":"hi"}
{"id":3,"cmd":"history","chat":"...","limit":100,"before":0}
{"id":4,"cmd":"read","chat":"...","message_id":"...","sender":"...","ts":1700000000}
```

Events:

```json
{"event":"status","state":"connected","me":"1555...@s.whatsapp.net"}
{"event":"qr","lines":["..."],"expires":20}
{"event":"paircode","code":"ABCD-EFGH"}
{"event":"chat","jid":"...","name":"Alice","kind":"dm","unread":0,"last_ts":1700000000}
{"event":"message","chat":"...","id":"...","sender":"...","sender_name":"Alice","ts":1700000000,"text":"hi","from_me":false,"is_group":false}
{"event":"sync","chats":12,"messages":340}
{"event":"error","message":"..."}
```

## Testing

```sh
make test
```

`tests/run.sh` builds both halves, starts the daemon with `--mock`, and
exercises login, chat listing, history, sending, receipts and the socket
permissions. Mock mode never touches the network.

Manual end-to-end check without a phone:

```sh
./daemon/weewassupd --mock --socket /tmp/wa.sock --state-dir /tmp/wa-state &
/set weewassup.daemon.socket /tmp/wa.sock
/set weewassup.daemon.state_dir /tmp/wa-state
/cwassup connect
/cwassup open Alice
```

## Layout

| Path | Purpose |
|------|---------|
| `weewassup.c` | plugin entry, config, commands, JSON event dispatch |
| `wassup_ipc.c` | unix socket, line framing, daemon spawn |
| `wassup_chat.c` | buffers, chat model, history/receipts |
| `daemon/` | Go sidecar (whatsmeow, SQLite, protocol) |
| `tests/` | mock integration test |

## License

BSD 2-Clause. See [LICENSE](LICENSE).
