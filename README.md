# weewassup

WhatsApp support for [WeeChat](https://weechat.org/), split into a native C
plugin (`weewassup.so`, command `/cwassup`) and a Go sidecar
(`weewassupd`) built on [whatsmeow](https://github.com/tulir/whatsmeow).

WhatsApp has no bot API for personal accounts. The multi-device protocol
(Noise handshake, Signal ratchets, protobuf, media keys) is implemented by
whatsmeow; the C plugin only owns WeeChat buffers, commands and the local
JSON protocol. That keeps the plugin small and the protocol layer
maintainable.

**Status:** text + media. Pairing (QR and phone code), live messages, sending,
receipts, contact/group names, initial history sync, local history, image /
video / audio / document download, file upload, `/icat` previews with
click-to-open, reactions, edits/deletes, view-once markers, group system
messages (live and in history), group management, sending quoted replies and
forwards, mention rendering/highlights, read-only WhatsApp channels, presence
for focused direct chats, mute/archive sync, disappearing-message expiry,
local history search, link preview titles, weemoji shortcode expansion, message
pinning, chat pinning, polls, starred/kept messages, chat info, chat export
(txt/json/html), read receipts in direct chats, server-buffer presence
nicklist, and offline re-parsing are implemented.
Typing uses WeeChat's built-in typing plugin.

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
- Optional: `icat.py` (weechat-icat) for previews; `ffmpeg` for video frames

```sh
make            # weewassup.so + daemon/weewassupd
make install    # ~/.local/share/weechat/plugins + ~/.local/bin
make install-icat  # only if you do not already have icat.py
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

Tab completion is generated from the command table: subcommands, chat names
and JIDs for `open`/`forget`, fixed options such as `-yes` and `-reset`,
weemoji shortcodes after `react`, and filenames after `upload`.

| Command | Purpose |
|---------|---------|
| `/cwassup connect` | Start the daemon if needed and connect |
| `/cwassup reconnect` | Reconnect the websocket |
| `/cwassup disconnect` | Drop the websocket, keep the paired session |
| `/cwassup logout -yes` | Unlink the device and delete the local session |
| `/cwassup pair <phone>` | Pair with a phone number instead of a QR code |
| `/cwassup status` | Connection, account and local database counts |
| `/cwassup chats` | List known chats |
| `/cwassup names` | Refresh DM names from contacts |
| `/cwassup contacts` | Pick a contact and start/open a direct chat |
| `/cwassup syncstate` | Force a full replay of deleted/muted/archived chat state |
| `/cwassup info` | Show chat type, flags, disappearing timer and group details |
| `/cwassup export [txt\|json\|html]` | Write the current chat transcript to `$XDG_DATA_HOME/weewassup/exports` |
| `/cwassup poll [question] [options] [max]` | Create a poll, or open a guided form |
| `/cwassup vote [<poll-id>] <option>...` | Vote in a poll, or pick a poll/options (toggle, then Send vote, for multi-select polls) |
| `/cwassup star [<id>]` / `unstar [<id>]` | Star a message, or pick one |
| `/cwassup starred` | List starred messages in this chat |
| `/cwassup keep [<id>]` / `unkeep [<id>]` | Keep a message in a disappearing chat |
| `/cwassup kept` | List kept messages in this chat |
| `/cwassup pinchat` / `unpinchat` | Pin this chat to the top of chat lists |
| `/cwassup groupset [<field> <value>]` | Change group name/description/locked/announce/expire/photo (JPEG path, or `remove`), or open a form |
| `/cwassup location <lat> <lng> [name]` | Send a location pin |
| `/cwassup contact <phone> [name]` | Send a contact card |
| `/cwassup sticker <file.webp>` | Send a WebP sticker |
| `/cwassup upload-cancel` | Cancel the current upload |
| `/cwassup open [<name\|jid\|phone>]` | Open a chat; picker when empty or ambiguous |
| `/cwassup history [count]` | Load local history into the current chat |
| `/cwassup more [count]` | Load older local history (up to 1000 messages) |
| `/cwassup search [-all] <text>` | Search local messages; Enter opens the selected chat |
| `/cwassup resync [count]` | Re-fetch recent history from the phone; repairs sender names |
| `/cwassup reparse [-all] [count]` | Re-run the parser over stored raw protobufs |
| `/cwassup create ["<name>" <phone\|jid> ...]` | Create a group, or open a guided form when arguments are missing |
| `/cwassup join <link>` | Join a group from a `chat.whatsapp.com` invite link |
| `/cwassup invite [-reset]` | Show the current group invite link, or reset it |
| `/cwassup follow <link\|code\|jid>` | Follow a WhatsApp channel from its invite link |
| `/cwassup unfollow [<link\|code\|jid>]` | Unfollow a channel (current buffer by default) |
| `/cwassup add [<phone\|jid> ...]` | Add members, or pick from contacts when no arguments |
| `/cwassup remove <phone\|jid> [...]` | Remove members from the current group |
| `/cwassup promote <phone\|jid> [...]` | Make members group admins |
| `/cwassup demote <phone\|jid> [...]` | Remove admin rights from members |
| `/cwassup members` | Pick a member to promote, demote or remove |
| `/cwassup leave -yes` | Leave the current group |
| `/cwassup expire <off\|24h\|7d\|90d>` | Set the chat's disappearing-message timer |
| `/cwassup mute [8h\|1d\|1w\|forever]` | Mute the current chat (default 8h) |
| `/cwassup unmute` | Unmute the current chat |
| `/cwassup archive` | Archive the current chat |
| `/cwassup unarchive` | Unarchive the current chat |
| `/cwassup forget [<name\|jid>] -yes` | Remove a chat and its media from local history only |
| `/cwassup clear -yes` | Clear local messages but keep the chat and its buffer |
| `/cwassup send <text>` | Send text to the current chat |
| `/cwassup reply [<text>]` | Reply to the latest incoming message, or pick a target when no text is given |
| `/cwassup reply -cancel` | Cancel a pending reply target |
| `/cwassup edit` | Pick one of your text messages and edit it |
| `/cwassup edit -cancel` | Cancel a pending edit |
| `/cwassup forward` | Pick a text message and a destination chat |
| `/cwassup pin` | Pick a message and pin it for everyone |
| `/cwassup unpin` | Pick a message and unpin it for everyone |
| `/cwassup delete` | Pick one of your messages and revoke it for everyone |
| `/cwassup react [<emoji>] [id]` | React to a message; no emoji opens a message and emoji picker |
| `/cwassup unreact [id]` | Remove your reaction from a message, defaulting to the latest |
| `/cwassup upload <file> [caption]` | Send a file to the current chat (progress is shown; `upload-cancel` stops it) |
| `/cwassup download` | Pick stored media without a local file and download it |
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

With `look.create_buffers` on (default), every known chat gets a buffer at
login. Chats with no messages yet are skipped. Buffers with no activity for
`look.hide_after_days` (default 30) are hidden from the buflist; a new message
or `/cwassup open <chat>` unhides them. `/cwassup chats` still lists hidden
chats. Set `hide_after_days` to `0` to keep everything visible, or
`create_buffers` to `off` for lazy creation.

Opening a group whose stored history has no participant metadata triggers one
automatic on-demand resync (up to 100 messages), so sender names repair without
a manual `/cwassup resync`.

LID chats are resolved through whatsmeow's LID↔phone map and the contact
store, so `123456789012345@lid` shows as `Example Name`. Unmapped LIDs keep
the LID until WhatsApp sends a mapping; `/cwassup names` retries the lookup. LID
message prefixes are rewritten in place when a mapping is found, so existing
buffers do not need a history reload. Business accounts use the verified name
from `GetUserInfo` / `WebMessageInfo.VerifiedBizName` when the contact store
has no name.

`/cwassup open` opens a known chat directly when the name, JID or phone number
is unambiguous. With no argument, or when several chats match a partial name,
it opens a picker instead of choosing one arbitrarily. `/cwassup contacts`
shows the address book in a picker so a direct chat can be started with
someone who has no local history yet.

Typing notifications go through WeeChat's typing plugin. Incoming composing
and paused states appear in the `typing` bar item, and your own typing in a
WhatsApp buffer is relayed back to WhatsApp. Both directions follow the typing
plugin options: set `typing.look.enabled_nicks on` to see others typing and
`typing.look.enabled_self on` to send your state. The typing plugin owns the
expiry timers, so stale states disappear on their own.

Focusing a direct chat also subscribes to that contact's presence. Online,
offline and last-seen state appear in the buffer title. WhatsApp privacy
settings can hide last seen; the title then only shows online or offline.

The server buffer nicklist lists known direct chats. Presence is learned on
connect for up to 15 recent chats, paced to avoid flooding WhatsApp, and for
chats you focus. Prefixes are `●` online, `◐` known last seen, `○` offline and
`·` unknown. Numeric/phone-only names, bare JIDs and punctuation-only names
are omitted until a contact name resolves. Clicking a nick opens that WhatsApp
chat; on other buffers the normal `/query <nick>` behaviour is preserved. The
original mouse binding is restored when the plugin unloads.

Disappearing-message timers are learned from incoming messages and group
setting changes. `/cwassup expire <off|24h|7d|90d>` sets the timer for the
current chat. Expired messages and their media are removed from local history
within about 30 seconds, and an open buffer reloads without them. Outgoing
messages in a disappearing chat carry the same timer. Messages stored before
this support was added have no expiry metadata, so they are not retroactively
removed.

Mute state syncs both ways: mutes set on the phone stop WeeChat notifications,
and `/cwassup mute [8h|1d|1w|forever]` or `/cwassup unmute` changes it from
WeeChat. Muted chats still highlight direct mentions, and `/cwassup chats`
marks them `[muted]`.

Archive state also syncs, and archived chats are hidden from the buflist until
a new message arrives or `/cwassup open` is used. `/cwassup archive` and
`/cwassup unarchive` change it from WeeChat; `/cwassup chats` marks them
`[archived]`.

## Group management

`/cwassup create "Name" <phone|jid> ...` creates a group; open the resulting
buffer to use it. With no arguments (or only a name) it opens a guided form:
enter the name, then comma-separated participants, and type `:submit`.
`:edit N`, `:review`, `:clear` and `:cancel` work at the form prompt. In a group
buffer, `/cwassup add`, `remove`, `promote` and
`demote` take one or more phone numbers or JIDs; `/cwassup add` with no
arguments opens the contacts picker instead. `/cwassup leave -yes` leaves the
group. `/cwassup join <link>` accepts a `chat.whatsapp.com` invite link, and
`/cwassup invite` prints the current group's link (`-reset` revokes the old one
first).
Phone numbers may be entered with spaces or a leading `+`. `/cwassup members` opens a picker of
participants with owner/admin/member roles; selecting someone opens a second
picker with the allowed actions. Changes made from the phone still appear as
grey system lines.

Deleting a chat on the phone removes its messages, media and WeeChat buffer
during the next app-state sync. Chats cleared on the phone keep their buffer
but lose all messages. For chats deleted before this sync handling existed,
use `/cwassup forget -yes` in the buffer, or
`/cwassup forget <name|jid> -yes` from anywhere. `forget` only removes local
history; it does not delete anything on WhatsApp. `/cwassup clear -yes` clears
messages, reactions and downloaded media but keeps the chat row and buffer,
mirroring a local “clear chat”.

## Channels

Followed WhatsApp channels appear as read-only buffers. The daemon lists
subscriptions on connect, fetches the latest posts for channels without local
history, and keeps a live-update subscription alive while connected. Join a
channel from WeeChat with `/cwassup follow
https://whatsapp.com/channel/<invite-code>` (a bare invite code or an
`@newsletter` JID works too); `/cwassup unfollow` leaves the current channel
buffer and drops its local chat.
`/cwassup resync` fetches the newest posts for the current channel. Channel
buffers refuse typing, sending, uploads and reactions; use the phone to post.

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
| `look.icat_enabled` | on | `/icat` previews + click-to-open |
| `look.icat_history_media` | on | Download missing history media for previews (newest 20, videos ≤32 MiB) |
| `look.create_buffers` | on | Create buffers for all known chats on login |
| `look.hide_after_days` | 30 | Hide known-chat buffers idle longer than this (0 = never) |
| `look.debug` | off | Log raw JSON in the server buffer |
| `look.color_nick` | cyan | Other users' nick color |
| `look.color_self` | green | Own nick color |
| `look.presence_auto_subscribe` | 15 | Recent DMs auto-subscribed for presence (0 = none) |
| `look.media_max_age_days` | 0 | Delete downloaded media older than this (0 = keep) |
| `look.media_max_size_mib` | 0 | Total downloaded-media cap in MiB, oldest first (0 = unlimited) |
| `look.notify_policy` | all | `all`, `mentions` (only mentions notify) or `off` |

### Multiple accounts

Run one daemon per WhatsApp account with `--account <name>`; the default
state directory and socket are namespaced (`.../weewassup/<name>/` and
`$XDG_RUNTIME_DIR/weewassup/<name>.sock`). Point a second WeeChat profile at
it with `weewassup.daemon.socket` / `weewassup.daemon.state_dir` (or start
the second daemon yourself). One plugin instance serves one account.

## History behaviour

WhatsApp does not let a linked device download arbitrary old cloud history.
The daemon therefore:

1. captures the initial **history sync** blobs the phone sends after pairing,
2. stores every live message, including your own sent messages,
3. serves `/cwassup history` and first-focus history from `history.db`.

History sync is bounded by what the phone chooses to send. Messages from
before pairing may be incomplete. There is no API to page backwards through
WhatsApp's cloud archive.

Each chat initially loads `look.history_count` messages. `/cwassup history
[count]` reloads with a specific limit and `/cwassup more [count]` raises the
current limit by `count`, up to 1000 messages. Both clear and reprint the
buffer from local history, so the oldest messages are available by scrolling
up afterwards.

`/cwassup search [-all] <text>` searches local history and opens a picker
showing sender, text, chat and time. Type to filter, use the arrow keys to
move, Enter to open the selected chat, and Esc to close. Without `-all` the
search is limited to the current WhatsApp chat; `-all` searches every chat.
Results only cover messages already stored locally.

`/cwassup reply` without text opens the same picker with the last 20 messages
in the current chat. Selecting one leaves the input prompt as `[reply]`; type
your message and press Enter to send it as a quote. `/cwassup reply -cancel`
clears the pending target. `/cwassup reply <text>` still replies directly to
the latest incoming message.

`/cwassup react` without an emoji picks a target message and then one of the
common reactions. `/cwassup react <emoji>` still reacts to the latest incoming
message, and `/cwassup react <emoji> <id>` targets a specific ID.

`/cwassup edit` opens a picker of your recent text messages. Selecting one
leaves the input prompt as `[edit]`; the next line replaces that message's
text. Quote and disappearing-message context are preserved. Media messages and
other people's messages are rejected. `/cwassup edit -cancel` clears a pending
edit.

`/cwassup forward` picks a recent message and then a destination chat.
Text messages are resent with WhatsApp's forwarded marker; link preview
title/description/thumbnail metadata is preserved. Media is forwarded by
uploading the locally downloaded file again. Media without a local file is
excluded from the picker. Forwarded messages display `[forwarded]` locally.

`/cwassup delete` opens a picker of your last 20 sent messages. Selecting one
asks for confirmation, then revokes it for everyone through WhatsApp. Deleted
and expired messages are excluded from the picker.

`/cwassup pin` and `/cwassup unpin` open a picker of recent messages and send
WhatsApp's pin/unpin-for-everyone protocol message. Pin duration is whatever
the official clients use for that chat; the plugin does not draw a separate
pin marker locally.

Sent messages show `me ✓`; delivered and read receipts in direct chats update
them to `me ✓✓`. Group receipts are not aggregated into ticks.

Messages carrying a link preview append a short `[link: title]` (or the
description when no title exists) after the message text. Titles are collapsed
to one line and truncated at 120 characters.

Outgoing `:shortcode:` emoji are expanded using `weemoji.json` from the
WeeChat data or shared directory, the same file used by wee-slack. This applies
to normal messages, replies, edits, upload captions and reactions; if the file
is missing, shortcodes are left untouched. In a WhatsApp chat buffer, typing
`:smi` and pressing Tab completes to `:smile:` using the same table.

On every connect the daemon refreshes contacts and newsletter metadata, group
names and disappearing-message timers, and fetches missed mute/archive/delete
app-state changes. It does not resync every chat's message history on connect;
that would hammer the phone. Per-chat history repair still happens on focus
when sender metadata is missing, and `/cwassup resync` remains manual.
`/cwassup syncstate` forces a full app-state replay to clean up state that
changed before this handling existed.

`/cwassup export` writes the current chat's local history to a timestamped
text file under `$XDG_DATA_HOME/weewassup/exports` (mode 0600). Each message
includes its timestamp, sender, text, local file path and reactions.

## Media

Incoming image, video, audio, document and sticker messages are stored in the
message row. The daemon downloads files up to 100 MiB to:

```text
$XDG_DATA_HOME/weewassup/media/<chat-jid>/<message-id>.<ext>
```

Files are `0600`, directories `0700`. Disable downloads with
`weewassupd --no-media` (run it yourself or restart the daemon).

After the message line, the plugin prints a dim `[file] name (size)` line and,
when `look.icat_enabled` is on:

- images: `/icat` preview,
- videos: first frame extracted with `ffmpeg` into
  `<file>.frame-<mtime>-<size>.png`, then `/icat`,
- audio/documents/stickers: no preview; the path line is still clickable.

Click a preview row or the `[file]` line to open the real file with
`xdg-open`. Clicking a video frame opens the video, not the thumbnail. The
clickable tag is the same `weeslack_file_<hex>` tag emitted by the patched
`icat.py` used by `weeslack-c`.

Media from ordinary history sync is not downloaded eagerly. When a buffer's
history finishes loading, the plugin asks the daemon to fetch the newest
missing images and videos (≤32 MiB) from the stored raw messages while
`look.icat_history_media` is on, so their previews appear at the buffer end
as downloads land; already-downloaded media previews in place on later
loads. `/cwassup resync` can also download media from the selected chat's
returned messages while the media keys are available; the keys are not
stored in SQLite. WhatsApp does not expose arbitrary old history, so resync
only covers messages it returns.

Upload:

```text
/cwassup upload /path/to/image.jpg holiday photo
```

The daemon detects image/video/audio/document by extension and MIME, uploads
and sends it. Files up to 100 MiB.

Media from the **initial history sync** is stored as a summary (kind, MIME,
name, size) but not downloaded: the sync blob does not retain the media keys
after ingestion, and old WhatsApp media is frequently expired. Live media is
downloaded normally.

`/cwassup download` lists stored media that still has raw protobuf keys but no
local file, and downloads the selected item on demand. Old media URLs often
return 403; `/cwassup resync` is still the better option for a recent batch.

`tools/icat.py` is vendored (MIT, see `tools/README.md`). `make install-icat`
installs it only when no `icat.py` exists, so it will not overwrite a working
setup.

## Daemon protocol

One JSON object per line in each direction, over a Unix stream socket.
Requests carry an `id`; replies echo `id` and `cmd`.

```json
{"id":1,"cmd":"login"}
{"id":2,"cmd":"send","chat":"15551230001@s.whatsapp.net","text":"hi"}
{"id":3,"cmd":"history","chat":"...","limit":100,"before":0}
{"id":4,"cmd":"read","chat":"...","message_id":"...","sender":"...","ts":1700000000}
{"id":5,"cmd":"upload","chat":"...","path":"/abs/file.jpg","caption":"hi"}
```

Events:

```json
{"event":"status","state":"connected","me":"1555...@s.whatsapp.net"}
{"event":"qr","lines":["..."],"expires":20}
{"event":"paircode","code":"ABCD-EFGH"}
{"event":"chat","jid":"...","name":"Alice","kind":"dm","unread":0,"last_ts":1700000000}
{"event":"message","chat":"...","id":"...","sender":"...","sender_name":"Alice","ts":1700000000,"text":"hi","from_me":false,"is_group":false}
{"event":"media","chat":"...","id":"...","path":"/abs/file.jpg","kind":"image","mime":"image/jpeg","size":1234}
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
| `wassup_preview.c` | `/icat` previews, ffmpeg frames, xdg-open tags |
| `daemon/` | Go sidecar (whatsmeow, SQLite, media, protocol) |
| `tools/icat.py` | vendored clickable weechat-icat (MIT) |
| `tests/` | mock integration test |

## License

BSD 2-Clause. See [LICENSE](LICENSE).
