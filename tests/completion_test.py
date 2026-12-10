import os

import weechat

weechat.register("completion_test", "test", "1.0", "GPL3",
                 "weewassup completion test", "", "")

RESULT = os.environ.get("WEEWASSUP_COMPLETION_RESULT",
                        "/tmp/weewassup-completion.txt")


def run(data, remaining_calls):
    out = open(RESULT, "w")
    buf = weechat.current_buffer()
    if not buf:
        out.write("FAIL no current buffer\n")
        out.close()
        return weechat.WEECHAT_RC_OK
    cases = [
        ("/cwassup sea", "/cwassup search ", "subcommand"),
        ("/cwassup logo", "/cwassup logout ", "subcommand prefix"),
        ("/cwassup fol", "/cwassup follow ", "follow subcommand"),
        ("/cwassup logout -", "/cwassup logout -yes ", "fixed option"),
        ("/cwassup invite -", "/cwassup invite -reset ", "fixed option 2"),
        ("/cwassup expire 2", "/cwassup expire 24h ", "expire value"),
        ("/cwassup mute f", "/cwassup mute forever ", "mute value"),
        ("/cwassup open Al", "/cwassup open Alice Example ", "chat name"),
        ("/cwassup open 1555", None, "chat jid prefix"),
        ("/cwassup forget Al", "/cwassup forget Alice Example ", "forget name"),
        ("/cwassup react :smi", "/cwassup react :smile: ", "react shortcode"),
        (":smi", ":smile: ", "input shortcode"),
        (":hea", None, "input shortcode prefix"),
    ]
    failures = 0
    for prefix, expected, label in cases:
        weechat.buffer_set(buf, "input", prefix)
        weechat.buffer_set(buf, "input_pos", str(len(prefix)))
        weechat.command(buf, "/input complete_next")
        got = weechat.buffer_get_string(buf, "input") or ""
        if expected is None:
            ok = got.startswith(prefix) and len(got) > len(prefix)
        else:
            ok = got == expected
        out.write("%s %s: %r -> %r (expected %r)\n"
                  % ("ok" if ok else "FAIL", label, prefix, got, expected))
        if not ok:
            failures += 1
    # A completed multi-word chat name must resolve and open the group.
    weechat.buffer_set(buf, "input", "/cwassup open Test Group ")
    weechat.command(buf, "/input send")
    group = weechat.buffer_search("weewassup", "default.Test_Group")
    if group:
        out.write("ok open completed name resolves\n")
    else:
        out.write("FAIL open completed name does not resolve\n")
        failures += 1
    weechat.buffer_set(buf, "input", "")
    out.write("failures=%d\n" % failures)
    out.close()
    return weechat.WEECHAT_RC_OK


weechat.hook_timer(1000, 0, 1, "run", "")
