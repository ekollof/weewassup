# TODO

Remaining work after the completion and weemoji changes. This is a working
list, not a promise; protocol limits are called out separately.

## Next

- [ ] Make `/cwassup` dispatch table-driven. `wassup_command_completions`
  already drives names and argument completion; move the if/else bodies into
  handler functions and point the table at them so a command is declared once.
- [ ] Add a headless completion test under `tests/` (subcommand, fixed option,
  chat name/JID, upload filename, `/cwassup react :short`, and message-input
  `:short`). Wire it into `make test` or a separate `make test-completion`.
- [ ] Poll support. The daemon already parses poll creation and result
  snapshots into summary text; expose options as structured data, add a picker
  and voting through `BuildPollVote`, and a form to create polls.
- [ ] Sticker support. Incoming stickers are downloaded as media but only get
  `[sticker]` text. Add a preview path (ffmpeg/ImageMagick frame for animated
  WebP) and, if whatsmeow exposes the required metadata, sending stickers.
- [ ] Location and contact cards. Static locations currently show only a name;
  add a coordinates/maps link, `/cwassup location` to send one, and show vCard
  details for `[contact: ...]` messages.
- [ ] Star / keep messages. `KeepInChatMessage` is parsed as `[kept in chat]`;
  add local starred/kept state and a picker if the protocol supports toggling.
- [ ] Group settings. Show and change description, announcement/locked mode
  and default disappearing timer; reuse the existing form/picker helpers.
- [ ] Pinned chats. Sync WhatsApp's per-chat pin state and expose it in the
  buflist/chats output, separate from message pinning.
- [ ] Presence tuning. Make the 15-DM auto-subscription cap configurable and
  keep focused-chat subscriptions working independently.
- [ ] Media retention. Add a configurable age/size limit and prune downloaded
  files (and optionally history rows) without touching the phone.

## Later / exploratory

- [ ] Multi-account support: the daemon and plugin currently assume one
  account and one socket.
- [ ] Additional export formats (JSON/HTML) next to the current text export.
- [ ] Upload progress events and cancellation for large files.
- [ ] Richer notification policy per chat (mentions only, muted chats, etc.)
  if WeeChat's notify plugin needs help beyond tags.
- [ ] Contact/participant completion for `add/remove/promote/demote` once group
  participant lists are cached in the plugin.
- [ ] More reaction picker entries / search, driven by the loaded weemoji map.

## Blocked or intentionally not planned

- [ ] Newsletter live updates are implemented but unverified: the test account
  follows no channels. Needs a channel to follow and a live post.
- [ ] DM disappearing timers cannot be queried on demand; the daemon learns
  them from messages/protocol events. Keep syncing when an event arrives.
- [ ] Group read receipts are not aggregated into ticks. One member reading
  does not mean everyone has; do not fake per-message group status.
- [ ] Arbitrary old cloud history cannot be fetched by a linked device.
  `/cwassup resync` only sees what WhatsApp returns.
- [ ] Initial-history media keys are not retained, so those files stay
  metadata-only. Live media and explicit resync downloads still work.
- [ ] View-once media stays a marker; downloading it would defeat the point.
