# TODO

Everything from the original list that the WhatsApp protocol allows is
implemented and covered by `make test` (mock protocol + Go unit tests +
headless completion test). What remains is either blocked on protocol
limits or needs a real account to verify.

## Done

- [x] Table-driven `/cwassup` dispatch: one `wassup_commands` table drives
  handlers, Tab completion, `/help` args and the help listing.
- [x] Headless completion regression test (`tests/run_completion.sh`, wired
  into `make test`): subcommands, fixed options, chat names/JIDs, `/cwassup
  react :short`, and message-input `:short`.
- [x] Polls: structured options from stored protobufs, `/cwassup poll`
  (form + direct), `/cwassup vote` picker/direct via `BuildPollVote`.
- [x] Stickers: sending WebP stickers, animated-sticker previews via ffmpeg
  frames; still stickers preview directly.
- [x] Location and contact cards: coordinates + OpenStreetMap link in
  incoming locations, vCard phone in incoming contacts, `/cwassup location`
  and `/cwassup contact` sending.
- [x] Star/keep: persisted `starred`/`kept` flags synced via app state and
  `KeepInChatMessage`, `/cwassup star|unstar|keep|unkeep` pickers and
  `/cwassup starred|kept` lists.
- [x] Group settings: `/cwassup groupset` form/direct for name, description,
  locked, announce and disappearing timer; description shown by `info`.
- [x] Pinned chats: app-state sync, pinned-first chat ordering, `[pinned]`
  markers, `/cwassup pinchat|unpinchat`.
- [x] Presence tuning: `look.presence_auto_subscribe` (default 15, 0
  disables auto-subscribe; focused chats still subscribe on demand).
- [x] Media retention: `look.media_max_age_days` / `look.media_max_size_mib`
  prune downloaded files oldest-first; message rows are kept.
- [x] Multi-account: `weewassupd --account <name>` runs side-by-side daemon
  instances with namespaced state/socket; use a second WeeChat profile per
  account (one plugin instance still serves one account).
- [x] Export formats: `/cwassup export [txt|json|html]`.
- [x] Upload progress events and `/cwassup upload-cancel`.
- [x] Notification policy: `look.notify_policy` = all|mentions|off.
- [x] Participant completion for add/remove/promote/demote from cached
  group members (`%(wassup_participants)`).
- [x] Reaction picker driven by the loaded weemoji map (searchable by
  typing in the picker; the picker holds up to 4096 entries).

## Blocked by WhatsApp protocol limits (documented, not faked)

- [ ] Newsletter live updates: history fetch and the live-update ingest
  path are verified against the WhatsApp channel (8 posts inserted on
  sync; a live update re-fetched and deduped). Two things remain
  unverified: (1) a brand-new post arriving via live update and being
  inserted/broadcast — passive, needs a live post on a followed channel;
  (2) one followed channel consistently returns an empty messages list
  from the server (subscription registered, live subscription active,
  still empty after subscribe-before-fetch), so its history stays empty
  until a post arrives via live updates. Code path:
  `daemon/newsletter.go` (ingest counts are logged there).
- [ ] DM disappearing timers cannot be queried on demand; the daemon learns
  them from messages/protocol events (`EPHEMERAL_SETTING`). Kept in sync
  when an event arrives; `/cwassup expire` still works for setting them.
- [ ] Group read receipts are not aggregated into ticks. One member reading
  does not mean everyone has; do not fake per-message group status.
- [ ] Arbitrary old cloud history cannot be fetched by a linked device.
  `/cwassup resync` only sees what WhatsApp returns.
- [ ] Initial-history media keys are not retained by history sync, so those
  files stay metadata-only. Live media and explicit resync downloads work.
- [ ] View-once media stays a marker; downloading it would defeat the point.
