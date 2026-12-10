#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <stdarg.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/types.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

#include <json-c/json.h>
#include <weechat/weechat-plugin.h>

#include "weewassup.h"
#include "wassup_emoji.h"
#include "wassup_form.h"
#include "wassup_picker.h"
#include "wassup_preview.h"

WEECHAT_PLUGIN_NAME("weewassup")
WEECHAT_PLUGIN_DESCRIPTION("WhatsApp support for WeeChat (whatsmeow bridge)")
WEECHAT_PLUGIN_VERSION(WEEWASSUP_VERSION)
WEECHAT_PLUGIN_AUTHOR("Emiel Kollof")
WEECHAT_PLUGIN_LICENSE("BSD-2-Clause")

struct t_weechat_plugin *weechat_plugin = NULL;
struct t_wassup_config wassup_config;
struct t_wassup_account *wassup_account = NULL;
int wassup_unloading = 0;

static int wassup_chats_print_pending = 0;
static struct json_object *wassup_pending_messages;
static struct t_hook *wassup_message_timer;

static void wassup_config_init(void);
static void wassup_config_free(void);
static int wassup_config_reload_cb(const void *pointer, void *data,
                                   struct t_config_file *config_file);
static int wassup_command_cb(const void *pointer, void *data,
                             struct t_gui_buffer *buffer, int argc,
                             char **argv, char **argv_eol);
static int wassup_autoconnect_cb(const void *pointer, void *data,
                                 int remaining_calls);
static int wassup_spawn_retry_cb(const void *pointer, void *data,
                                 int remaining_calls);
static int wassup_open_file_cb(const void *pointer, void *data,
                               const char *signal,
                               struct t_hashtable *hashtable);
static void wassup_cmd_open(const char *needle);
static struct t_wassup_chat *wassup_find_chat(const char *needle);
static struct wassup_picker_entry *wassup_chat_entries(const char *needle,
                                                       size_t *out_count);
static void wassup_open_select_cb(const struct wassup_picker_entry *entry,
                                  void *data);
static void wassup_participants_add(const char *jid, const char *name);
static void wassup_participants_clear(void);

static const char *
wassup_jstr(struct json_object *obj, const char *key)
{
    struct json_object *value = NULL;

    if (!obj || !key)
        return NULL;
    if (!json_object_object_get_ex(obj, key, &value))
        return NULL;
    if (json_object_is_type(value, json_type_string))
        return json_object_get_string(value);
    return NULL;
}

static long long
wassup_jll(struct json_object *obj, const char *key, long long def)
{
    struct json_object *value = NULL;

    if (!obj || !key)
        return def;
    if (!json_object_object_get_ex(obj, key, &value))
        return def;
    if (!json_object_is_type(value, json_type_int))
        return def;
    return (long long)json_object_get_int64(value);
}

static int
wassup_jbool(struct json_object *obj, const char *key)
{
    struct json_object *value = NULL;

    if (!obj || !key)
        return 0;
    if (!json_object_object_get_ex(obj, key, &value))
        return 0;
    return json_object_get_boolean(value) ? 1 : 0;
}

static void
wassup_trim_whitespace(char *s)
{
    size_t len;
    char *start;

    if (!s)
        return;
    start = s;
    while (*start == ' ' || *start == '\t' || *start == '\n' || *start == '\r')
        start++;
    if (start != s)
        memmove(s, start, strlen(start) + 1);
    len = strlen(s);
    while (len > 0)
    {
        char c = s[len - 1];

        if (c != ' ' && c != '\t' && c != '\n' && c != '\r')
            break;
        s[--len] = '\0';
    }
}

static void
wassup_sanitize_text(char *s)
{
    if (!s)
        return;
    for (; *s; s++)
    {
        if ((unsigned char)*s < 32 || (unsigned char)*s == 127)
            *s = ' ';
    }
    wassup_utf8_fix(s);
}

static void
wassup_set_string(char **dst, const char *value)
{
    char *copy = NULL;

    if (value)
    {
        copy = strdup(value);
        if (!copy)
            return;
    }
    free(*dst);
    *dst = copy;
}

static void
wassup_expand_path(const char *in, char *out, size_t out_size)
{
    const char *home;

    if (!in || !in[0])
    {
        snprintf(out, out_size, "%s", in ? in : "");
        return;
    }
    if (in[0] == '~' && (in[1] == '/' || in[1] == '\0'))
    {
        home = getenv("HOME");
        if (home && home[0])
        {
            snprintf(out, out_size, "%s%s", home, in + 1);
            return;
        }
    }
    snprintf(out, out_size, "%s", in);
}

void
wassup_resolve_state_dir(char *out, size_t out_size)
{
    const char *cfg = weechat_config_string(wassup_config.daemon_state_dir);
    const char *xdg;
    const char *home;

    if (cfg && cfg[0])
    {
        wassup_expand_path(cfg, out, out_size);
        return;
    }
    xdg = getenv("XDG_DATA_HOME");
    if (xdg && xdg[0])
    {
        snprintf(out, out_size, "%s/weewassup", xdg);
        return;
    }
    home = getenv("HOME");
    if (home && home[0])
    {
        snprintf(out, out_size, "%s/.local/share/weewassup", home);
        return;
    }
    snprintf(out, out_size, "/tmp/weewassup");
}

void
wassup_resolve_socket(char *out, size_t out_size)
{
    const char *cfg = weechat_config_string(wassup_config.daemon_socket);
    const char *runtime;
    char state[512];

    if (cfg && cfg[0])
    {
        snprintf(out, out_size, "%s", cfg);
        return;
    }
    runtime = getenv("XDG_RUNTIME_DIR");
    if (runtime && runtime[0])
    {
        snprintf(out, out_size, "%s/weewassup/weewassup.sock", runtime);
        return;
    }
    wassup_resolve_state_dir(state, sizeof(state));
    snprintf(out, out_size, "%s/weewassup.sock", state);
}

void
wassup_printf(const char *fmt, ...)
{
    char message[8192];
    va_list ap;

    va_start(ap, fmt);
    vsnprintf(message, sizeof(message), fmt, ap);
    va_end(ap);
    wassup_utf8_fix(message);
    wassup_utf8_trim(message);
    weechat_printf(wassup_account ? wassup_account->server_buffer : NULL,
                   "%s", message);
}

void
wassup_error(const char *fmt, ...)
{
    char message[4096];
    va_list ap;

    va_start(ap, fmt);
    vsnprintf(message, sizeof(message), fmt, ap);
    va_end(ap);
    wassup_utf8_fix(message);
    wassup_utf8_trim(message);
    weechat_printf(wassup_account ? wassup_account->server_buffer : NULL,
                   "%sweewassup: %s", weechat_prefix("error"), message);
}

struct json_object *
wassup_request_new(struct t_wassup_account *account, const char *cmd)
{
    struct json_object *request;

    if (!account || !cmd)
        return NULL;
    request = json_object_new_object();
    if (!request)
        return NULL;
    account->next_request_id++;
    json_object_object_add(request, "id",
                           json_object_new_int(account->next_request_id));
    json_object_object_add(request, "cmd", json_object_new_string(cmd));
    return request;
}

int
wassup_request_send(struct t_wassup_account *account,
                    struct json_object *request)
{
    (void)account;
    if (!request)
        return -1;
    if (!wassup_ipc_is_connected())
    {
        wassup_error("not connected to weewassupd (run /cwassup connect)");
        json_object_put(request);
        return -1;
    }
    if (wassup_ipc_send_json(request) != 0)
    {
        wassup_error("failed to send request to weewassupd");
        return -1;
    }
    return 0;
}

static void
wassup_debug_line(const char *direction, const char *line)
{
    char trimmed[1024];

    if (!weechat_config_boolean(wassup_config.look_debug) || !line)
        return;
    snprintf(trimmed, sizeof(trimmed), "%s", line);
    wassup_utf8_fix(trimmed);
    wassup_utf8_trim(trimmed);
    wassup_printf("%s[%s] %s", weechat_color("darkgray"), direction, trimmed);
}

static void
wassup_account_set_state(const char *state, const char *me, const char *reason)
{
    int changed;

    if (!wassup_account || !state)
        return;
    changed = !wassup_account->state || strcmp(wassup_account->state, state) != 0;
    wassup_set_string(&wassup_account->state, state);
    if (me && me[0])
        wassup_set_string(&wassup_account->me, me);

    if (!changed)
        return;

    if (strcmp(state, "connected") == 0)
    {
        wassup_printf("%sWhatsApp connected%s%s%s", weechat_prefix("network"),
                      (wassup_account->me && wassup_account->me[0]) ? " as " : "",
                      (wassup_account->me && wassup_account->me[0]) ? wassup_account->me : "",
                      "");
    }
    else if (strcmp(state, "connecting") == 0)
    {
        wassup_printf("%sWhatsApp connecting...", weechat_prefix("network"));
    }
    else if (strcmp(state, "qr") == 0)
    {
        wassup_printf("%sWhatsApp: link this device with the QR code below",
                      weechat_prefix("network"));
    }
    else if (strcmp(state, "paircode") == 0)
    {
        wassup_printf("%sWhatsApp: enter the pairing code shown below on your phone",
                      weechat_prefix("network"));
    }
    else if (strcmp(state, "logged_out") == 0)
    {
        wassup_printf("%sWhatsApp: logged out / device unlinked",
                      weechat_prefix("network"));
    }
    else if (strcmp(state, "disconnected") == 0)
    {
        wassup_printf("%sWhatsApp disconnected%s%s", weechat_prefix("network"),
                      (reason && reason[0]) ? ": " : "",
                      (reason && reason[0]) ? reason : "");
    }
    if (wassup_account)
    {
        if (strcmp(state, "connected") == 0)
        {
            struct t_wassup_chat *current =
                wassup_chat_from_buffer(weechat_current_buffer());

            if (current)
                wassup_chat_request_presence(current);
        }
        else
        {
            wassup_chats_clear_presence(wassup_account);
        }
    }
}

static void
wassup_print_chat_list(struct json_object *chats)
{
    size_t i, size;

    if (!chats || !json_object_is_type(chats, json_type_array))
        return;
    size = json_object_array_length(chats);
    wassup_printf("%s%d chat%s", weechat_prefix("network"), (int)size,
                  size == 1 ? "" : "s");
    for (i = 0; i < size && i < 40; i++)
    {
        struct json_object *c = json_object_array_get_idx(chats, i);
        const char *jid = wassup_jstr(c, "jid");
        const char *name = wassup_jstr(c, "name");
        const char *kind = wassup_jstr(c, "kind");
        int unread = (int)wassup_jll(c, "unread", 0);
        int muted = wassup_jbool(c, "muted");
        int archived = wassup_jbool(c, "archived");
        int pinned = wassup_jbool(c, "pinned");
        char name_buf[256];
        char jid_buf[256];
        const char *kind_text;

        snprintf(name_buf, sizeof(name_buf), "%s",
                 (name && name[0]) ? name : ((jid && jid[0]) ? jid : "?"));
        snprintf(jid_buf, sizeof(jid_buf), "%s", jid ? jid : "");
        wassup_utf8_fix(name_buf);
        wassup_utf8_fix(jid_buf);
        wassup_utf8_trim(name_buf);
        wassup_utf8_trim(jid_buf);
        kind_text = "dm   ";
        if (kind && strcmp(kind, "group") == 0)
            kind_text = "group";
        else if (kind && strcmp(kind, "channel") == 0)
            kind_text = "chan ";

        wassup_printf("  %s%-28s%s %s%s%s%s%s%s%s",
                      weechat_color("white"),
                      name_buf,
                      weechat_color("reset"),
                      kind_text,
                      pinned ? "  [pinned]" : "",
                      unread > 0 ? "  " : "",
                      unread > 0 ? "[unread]" : "",
                      muted ? "  [muted]" : "",
                      archived ? "  [archived]" : "",
                      "");
        if (jid_buf[0] && name_buf[0] && strcmp(name_buf, jid_buf) != 0)
            wassup_printf("      %s%s%s", weechat_color("darkgray"), jid_buf,
                          weechat_color("reset"));
    }
    if (size > 40)
        wassup_printf("  ... and %d more", (int)size - 40);
}

static void
wassup_handle_message(struct json_object *obj)
{
    const char *jid = wassup_jstr(obj, "chat");
    const char *name = wassup_jstr(obj, "chat_name");
    const char *id = wassup_jstr(obj, "id");
    const char *sender = wassup_jstr(obj, "sender");
    const char *sender_name = wassup_jstr(obj, "sender_name");
    const char *text = wassup_jstr(obj, "text");
    const char *media_path = wassup_jstr(obj, "media_path");
    const char *media_mime = wassup_jstr(obj, "media_mime");
    const char *media_name = wassup_jstr(obj, "media_name");
    long long media_size = wassup_jll(obj, "media_size", 0);
    long long ts = wassup_jll(obj, "ts", 0);
    int from_me = wassup_jbool(obj, "from_me");
    int is_group = wassup_jbool(obj, "is_group");
    int mentions_me = wassup_jbool(obj, "mentions_me");
    struct t_wassup_chat *chat;

    if (!jid || !jid[0] || !text)
        return;
    chat = wassup_chat_ensure(wassup_account, jid, name,
                              is_group ? "group" : "dm", 1);
    if (!chat)
        return;

    if (!from_me && !(sender_name && strcmp(sender_name, "system") == 0))
    {
        if (id)
            wassup_set_string(&chat->last_in_id, id);
        if (sender)
            wassup_set_string(&chat->last_in_sender, sender);
        chat->last_in_ts = ts;
    }
    wassup_chat_print(chat, ts, from_me, sender_name, text, id,
                      wassup_jstr(obj, "reactions"), 0, mentions_me,
                      (int)wassup_jll(obj, "status", 0));
    if (media_path && media_path[0])
        wassup_chat_print_media(chat, media_path, media_mime, media_name,
                                media_size);

    if (!from_me && !(sender_name && strcmp(sender_name, "system") == 0))
        wassup_chat_set_typing(chat, sender_name, "off");

    if (is_group)
    {
        if (name && name[0])
            wassup_chat_update(wassup_account, jid, name, "group", -1, ts);
        else
            wassup_chat_update(wassup_account, jid, NULL, "group", -1, ts);
    }

    if (!from_me && !(sender_name && strcmp(sender_name, "system") == 0) &&
        chat->buffer && weechat_current_buffer() == chat->buffer)
        wassup_chat_send_read(chat);
}

static int
wassup_message_waiting_for_preview(struct json_object *obj)
{
    struct t_wassup_chat *chat =
        wassup_chat_search(wassup_account, wassup_jstr(obj, "chat"));

    return chat && chat->buffer && wassup_preview_pending(chat->buffer);
}

static int
wassup_message_timer_cb(const void *pointer, void *data, int remaining_calls)
{
    size_t i = 0;

    (void)pointer;
    (void)data;
    (void)remaining_calls;
    while (i < json_object_array_length(wassup_pending_messages))
    {
        struct json_object *obj =
            json_object_array_get_idx(wassup_pending_messages, i);

        if (wassup_message_waiting_for_preview(obj))
        {
            i++;
            continue;
        }
        wassup_handle_message(obj);
        json_object_array_del_idx(wassup_pending_messages, i, 1);
    }
    if (json_object_array_length(wassup_pending_messages) == 0)
    {
        weechat_unhook(wassup_message_timer);
        wassup_message_timer = NULL;
        json_object_put(wassup_pending_messages);
        wassup_pending_messages = NULL;
    }
    return WEECHAT_RC_OK;
}

static void
wassup_dispatch_message(struct json_object *obj)
{
    if (!wassup_message_timer && !wassup_message_waiting_for_preview(obj))
    {
        wassup_handle_message(obj);
        return;
    }
    if (!wassup_pending_messages)
        wassup_pending_messages = json_object_new_array();
    if (wassup_pending_messages && !wassup_message_timer)
        wassup_message_timer = weechat_hook_timer(
            50, 0, 0, &wassup_message_timer_cb, NULL, NULL);
    if (wassup_message_timer)
    {
        json_object_get(obj);
        if (json_object_array_add(wassup_pending_messages, obj) == 0)
            return;
        json_object_put(obj);
    }
    wassup_handle_message(obj);
}

static void
wassup_handle_chat(struct json_object *obj)
{
    const char *jid = wassup_jstr(obj, "jid");
    const char *name = wassup_jstr(obj, "name");
    const char *kind = wassup_jstr(obj, "kind");
    int unread = (int)wassup_jll(obj, "unread", -1);
    long long last_ts = wassup_jll(obj, "last_ts", 0);
    int needs_sync = wassup_jbool(obj, "needs_sync");
    int muted = wassup_jbool(obj, "muted");
    int archived = wassup_jbool(obj, "archived");
    struct t_wassup_chat *chat;
    int create;

    if (!jid || !jid[0])
        return;
    create = weechat_config_boolean(wassup_config.look_create_buffers) &&
             (last_ts > 0 || unread > 0);
    chat = wassup_chat_ensure(wassup_account, jid, name,
                              (kind && kind[0]) ? kind : "dm", create);
    if (!chat)
        return;
    chat->muted = muted;
    chat->archived = archived;
    chat->pinned = wassup_jbool(obj, "pinned");
    /* A focused chat is read, even if a chat event races the receipt. */
    if (chat->buffer && weechat_current_buffer() == chat->buffer)
        unread = 0;
    wassup_chat_update(wassup_account, jid, name, kind, unread, last_ts);
    if (chat)
        chat->needs_sync = needs_sync;
    if (chat->buffer)
    {
        char short_name[64];
        const char *display = (chat->name && chat->name[0]) ? chat->name : jid;

        weechat_buffer_set(chat->buffer, "localvar_set_channel", display);
        snprintf(short_name, sizeof(short_name), "%s", display);
        if (strlen(short_name) > 32)
            short_name[32] = '\0';
        wassup_utf8_trim(short_name);
        weechat_buffer_set(chat->buffer, "short_name", short_name);
    }
    wassup_server_nicklist_refresh(wassup_account);
}

static void
wassup_handle_history(struct json_object *obj, const char *fallback_jid)
{
    const char *jid = wassup_jstr(obj, "chat");
    struct json_object *messages = NULL;
    struct t_wassup_chat *chat;

    if (!jid || !jid[0])
        jid = fallback_jid;
    if (!jid || !jid[0])
        return;
    if (!json_object_object_get_ex(obj, "messages", &messages))
        return;
    chat = wassup_chat_search(wassup_account, jid);
    if (!chat)
        chat = wassup_chat_ensure(wassup_account, jid, NULL, "dm", 0);
    if (!chat)
        return;
    wassup_chat_print_history(chat, messages);
}

static void
wassup_search_select_cb(const struct wassup_picker_entry *entry, void *data)
{
    (void)data;
    if (entry && entry->value[0])
        wassup_cmd_open(entry->value);
}

static char wassup_picker_chat[256];

static void
wassup_reply_target_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct t_wassup_chat *chat;

    (void)data;
    if (!entry || !entry->value[0] || !wassup_picker_chat[0])
        return;
    chat = wassup_chat_search(wassup_account, wassup_picker_chat);
    if (!chat)
        return;
    wassup_chat_set_reply_target(chat, entry->value, entry->aux);
    wassup_cmd_open(wassup_picker_chat);
    if (chat->buffer)
    {
        char label[192];

        snprintf(label, sizeof(label), "%s", entry->label);
        wassup_sanitize_text(label);
        wassup_utf8_trim(label);
        weechat_printf(chat->buffer,
                       "%sreplying to %s; type your message and press Enter "
                       "(/cwassup reply -cancel to cancel)",
                       weechat_prefix("network"), label);
    }
}

static char wassup_member_chat[256];
static char wassup_member_jid[256];
static char wassup_member_name[192];

static void
wassup_member_action_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct json_object *request;
    struct json_object *participants;
    const char *action;

    (void)data;
    if (!entry || !entry->value[0] || strcmp(entry->value, "cancel") == 0)
        return;
    action = entry->value;
    request = wassup_request_new(wassup_account, action);
    if (!request)
        return;
    json_object_object_add(request, "chat",
                           json_object_new_string(wassup_member_chat));
    participants = json_object_new_array();
    if (participants)
    {
        json_object_array_add(participants,
                              json_object_new_string(wassup_member_jid));
        json_object_object_add(request, "participants", participants);
    }
    wassup_request_send(wassup_account, request);
    wassup_printf("%srequested %s for %s", weechat_prefix("network"), action,
                  wassup_member_name);
}

static void
wassup_member_select_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct wassup_picker_entry actions[5];
    struct wassup_picker_entry *action;
    char title[256];
    size_t count = 0;

    (void)data;
    if (!entry || !entry->value[0])
        return;
    snprintf(wassup_member_jid, sizeof(wassup_member_jid), "%s", entry->value);
    snprintf(wassup_member_name, sizeof(wassup_member_name), "%s",
             entry->label);
    if (!entry->value_int)
    {
        if (strcmp(entry->aux, "member") == 0)
        {
            action = &actions[count++];
            snprintf(action->label, sizeof(action->label),
                     "Promote to admin");
            snprintf(action->value, sizeof(action->value), "promote");
        }
        else if (strcmp(entry->aux, "admin") == 0)
        {
            action = &actions[count++];
            snprintf(action->label, sizeof(action->label),
                     "Demote to member");
            snprintf(action->value, sizeof(action->value), "demote");
        }
        action = &actions[count++];
        snprintf(action->label, sizeof(action->label), "Remove from group");
        snprintf(action->value, sizeof(action->value), "remove");
    }
    action = &actions[count++];
    snprintf(action->label, sizeof(action->label), "Cancel");
    snprintf(action->value, sizeof(action->value), "cancel");
    snprintf(title, sizeof(title), "Manage %s", entry->label);
    wassup_picker_open("member-action", title, actions, count,
                       &wassup_member_action_cb, NULL, NULL);
}

static char wassup_delete_chat[256];
static char wassup_delete_id[256];

static void
wassup_delete_confirm_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct json_object *request;

    (void)data;
    if (!entry || strcmp(entry->value, "delete") != 0 ||
        !wassup_delete_chat[0] || !wassup_delete_id[0])
        return;
    request = wassup_request_new(wassup_account, "delete");
    if (!request)
        return;
    json_object_object_add(request, "chat",
                           json_object_new_string(wassup_delete_chat));
    json_object_object_add(request, "message_id",
                           json_object_new_string(wassup_delete_id));
    wassup_request_send(wassup_account, request);
    wassup_printf("%sdelete requested", weechat_prefix("network"));
}

static void
wassup_delete_select_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct wassup_picker_entry actions[2];

    (void)data;
    if (!entry || !entry->value[0])
        return;
    snprintf(wassup_delete_id, sizeof(wassup_delete_id), "%s", entry->value);
    snprintf(actions[0].label, sizeof(actions[0].label),
             "Delete for everyone");
    snprintf(actions[0].value, sizeof(actions[0].value), "delete");
    actions[0].selectable = 1;
    snprintf(actions[1].label, sizeof(actions[1].label), "Cancel");
    snprintf(actions[1].value, sizeof(actions[1].value), "cancel");
    actions[1].selectable = 1;
    wassup_picker_open("delete-confirm", "Delete this message?", actions, 2,
                       &wassup_delete_confirm_cb, NULL, NULL);
}

static char wassup_edit_chat[256];

static void
wassup_edit_select_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct t_wassup_chat *chat;

    (void)data;
    if (!entry || !entry->value[0] || !wassup_edit_chat[0])
        return;
    chat = wassup_chat_search(wassup_account, wassup_edit_chat);
    if (!chat)
        return;
    wassup_chat_set_edit_target(chat, entry->value);
    wassup_cmd_open(wassup_edit_chat);
    if (chat->buffer)
        weechat_printf(chat->buffer,
                       "%sedit target selected; type the replacement text and "
                       "press Enter (/cwassup edit -cancel to cancel)",
                       weechat_prefix("network"));
}

static char wassup_forward_source[256];
static char wassup_forward_id[256];

static void
wassup_forward_chat_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct json_object *request;

    (void)data;
    if (!entry || !entry->value[0] || !wassup_forward_source[0] ||
        !wassup_forward_id[0])
        return;
    request = wassup_request_new(wassup_account, "forward");
    if (!request)
        return;
    json_object_object_add(request, "chat",
                           json_object_new_string(entry->value));
    json_object_object_add(request, "source",
                           json_object_new_string(wassup_forward_source));
    json_object_object_add(request, "message_id",
                           json_object_new_string(wassup_forward_id));
    wassup_request_send(wassup_account, request);
    wassup_printf("%sforward requested to %s", weechat_prefix("network"),
                  entry->label);
}

static void
wassup_forward_msg_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct wassup_picker_entry *entries;
    size_t count = 0;

    (void)data;
    if (!entry || !entry->value[0])
        return;
    snprintf(wassup_forward_id, sizeof(wassup_forward_id), "%s",
             entry->value);
    entries = wassup_chat_entries(NULL, &count);
    if (!entries || count == 0)
    {
        wassup_error("no destination chats available");
        free(entries);
        return;
    }
    if (!wassup_picker_open("forward-chat", "Forward to...", entries, count,
                            &wassup_forward_chat_cb, NULL, NULL))
        wassup_error("could not open the destination picker");
    free(entries);
}

static char wassup_download_chat[256];

static void
wassup_download_select_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct json_object *request;

    (void)data;
    if (!entry || !entry->value[0] || !wassup_download_chat[0])
        return;
    request = wassup_request_new(wassup_account, "download");
    if (!request)
        return;
    json_object_object_add(request, "chat",
                           json_object_new_string(wassup_download_chat));
    json_object_object_add(request, "message_id",
                           json_object_new_string(entry->value));
    wassup_request_send(wassup_account, request);
    wassup_printf("%sdownloading media...", weechat_prefix("network"));
}

static int wassup_pin_action;
static char wassup_pin_chat[256];
static char wassup_poll_chat[256];
static char wassup_vote_poll_id[256];
static char wassup_vote_options[12][192];
static size_t wassup_vote_option_count;
static int wassup_vote_max;
static char wassup_vote_selected[12][192];
static size_t wassup_vote_selected_count;
static char wassup_flag_chat[256];
static char wassup_flag_cmd[16];
static long long wassup_upload_id;

static int
wassup_vote_is_selected(const char *option)
{
    size_t i;

    for (i = 0; i < wassup_vote_selected_count; i++)
    {
        if (strcmp(wassup_vote_selected[i], option) == 0)
            return 1;
    }
    return 0;
}

static void
wassup_send_vote(void)
{
    struct json_object *request;
    struct json_object *options;
    size_t i;

    if (!wassup_poll_chat[0] || !wassup_vote_poll_id[0])
        return;
    if (wassup_vote_selected_count == 0)
    {
        wassup_error("no poll options selected");
        return;
    }
    request = wassup_request_new(wassup_account, "vote");
    if (!request)
        return;
    json_object_object_add(request, "chat",
                           json_object_new_string(wassup_poll_chat));
    json_object_object_add(request, "message_id",
                           json_object_new_string(wassup_vote_poll_id));
    options = json_object_new_array();
    if (options)
    {
        for (i = 0; i < wassup_vote_selected_count; i++)
            json_object_array_add(options,
                                  json_object_new_string(
                                      wassup_vote_selected[i]));
        json_object_object_add(request, "options", options);
    }
    wassup_request_send(wassup_account, request);
}

static void wassup_vote_option_cb(const struct wassup_picker_entry *entry,
                                  void *data);

static void
wassup_open_vote_options(void)
{
    struct wassup_picker_entry entries[13];
    size_t i, count = 0;
    int multi = wassup_vote_max > 1;

    memset(entries, 0, sizeof(entries));
    for (i = 0; i < wassup_vote_option_count; i++)
    {
        struct wassup_picker_entry *entry = &entries[count++];

        if (multi)
            snprintf(entry->label, sizeof(entry->label), "[%s] %.185s",
                     wassup_vote_is_selected(wassup_vote_options[i]) ? "x"
                                                                     : " ",
                     wassup_vote_options[i]);
        else
            snprintf(entry->label, sizeof(entry->label), "%.191s",
                     wassup_vote_options[i]);
        snprintf(entry->value, sizeof(entry->value), "%.255s",
                 wassup_vote_options[i]);
        entry->selectable = 1;
    }
    if (multi)
    {
        struct wassup_picker_entry *done = &entries[count++];

        snprintf(done->label, sizeof(done->label), "Send vote (%zu selected)",
                 wassup_vote_selected_count);
        snprintf(done->value, sizeof(done->value), "__done__");
        done->selectable = 1;
    }
    wassup_picker_open("vote-option",
                       multi ? "Vote (toggle options, then Send vote)" : "Vote",
                       entries, count, &wassup_vote_option_cb, NULL, NULL);
}

static void
wassup_vote_option_cb(const struct wassup_picker_entry *entry, void *data)
{
    (void)data;
    if (!entry || !entry->value[0])
        return;
    if (wassup_vote_max <= 1)
    {
        snprintf(wassup_vote_selected[0],
                 sizeof(wassup_vote_selected[0]), "%s", entry->value);
        wassup_vote_selected_count = 1;
        wassup_send_vote();
        return;
    }
    if (strcmp(entry->value, "__done__") == 0)
    {
        wassup_send_vote();
        wassup_vote_selected_count = 0;
        return;
    }
    if (wassup_vote_is_selected(entry->value))
    {
        size_t i;

        for (i = 0; i < wassup_vote_selected_count; i++)
        {
            if (strcmp(wassup_vote_selected[i], entry->value) == 0)
            {
                size_t j;

                for (j = i + 1; j < wassup_vote_selected_count; j++)
                    snprintf(wassup_vote_selected[j],
                             sizeof(wassup_vote_selected[j]), "%s",
                             wassup_vote_selected[j + 1]);
                wassup_vote_selected_count--;
                break;
            }
        }
    }
    else if (wassup_vote_selected_count < (size_t)wassup_vote_max)
    {
        snprintf(wassup_vote_selected[wassup_vote_selected_count],
                 sizeof(wassup_vote_selected[0]), "%s", entry->value);
        wassup_vote_selected_count++;
    }
    else
    {
        wassup_error("this poll allows at most %d options", wassup_vote_max);
    }
    wassup_open_vote_options();
}

/* entry->aux carries the poll options joined with commas (see the
 * polltargets response handler). */
static void
wassup_poll_select_cb(const struct wassup_picker_entry *entry, void *data)
{
    char copy[256];
    char *save = NULL;
    char *token;

    (void)data;
    if (!entry || !entry->value[0])
        return;
    snprintf(wassup_vote_poll_id, sizeof(wassup_vote_poll_id), "%s",
             entry->value);
    wassup_vote_max = entry->value_int > 0 ? entry->value_int : 1;
    wassup_vote_selected_count = 0;
    wassup_vote_option_count = 0;
    snprintf(copy, sizeof(copy), "%s", entry->aux);
    for (token = strtok_r(copy, ",", &save);
         token &&
         wassup_vote_option_count <
             sizeof(wassup_vote_options) / sizeof(wassup_vote_options[0]);
         token = strtok_r(NULL, ",", &save))
    {
        wassup_trim_whitespace(token);
        if (!token[0])
            continue;
        snprintf(wassup_vote_options[wassup_vote_option_count],
                 sizeof(wassup_vote_options[0]), "%s", token);
        wassup_vote_option_count++;
    }
    if (wassup_vote_option_count == 0)
    {
        wassup_error("this poll has no options we can vote on");
        return;
    }
    wassup_open_vote_options();
}

static void
wassup_flag_select_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct json_object *request;

    (void)data;
    if (!entry || !entry->value[0] || !wassup_flag_chat[0] ||
        !wassup_flag_cmd[0])
        return;
    request = wassup_request_new(wassup_account, wassup_flag_cmd);
    if (!request)
        return;
    json_object_object_add(request, "chat",
                           json_object_new_string(wassup_flag_chat));
    json_object_object_add(request, "message_id",
                           json_object_new_string(entry->value));
    wassup_request_send(wassup_account, request);
}

static void
wassup_flagged_select_cb(const struct wassup_picker_entry *entry, void *data)
{
    (void)data;
    if (entry && entry->value[0])
        wassup_cmd_open(entry->value);
}

static void
wassup_pin_select_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct json_object *request;

    (void)data;
    if (!entry || !entry->value[0] || !wassup_pin_chat[0])
        return;
    request = wassup_request_new(wassup_account,
                                 wassup_pin_action ? "pin" : "unpin");
    if (!request)
        return;
    json_object_object_add(request, "chat",
                           json_object_new_string(wassup_pin_chat));
    json_object_object_add(request, "message_id",
                           json_object_new_string(entry->value));
    wassup_request_send(wassup_account, request);
}

static char wassup_react_chat[256];
static char wassup_react_id[256];

static void
wassup_react_emoji_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct json_object *request;

    (void)data;
    if (!entry || !entry->value[0] || !wassup_react_chat[0] ||
        !wassup_react_id[0])
        return;
    request = wassup_request_new(wassup_account, "react");
    if (!request)
        return;
    json_object_object_add(request, "chat",
                           json_object_new_string(wassup_react_chat));
    json_object_object_add(request, "message_id",
                           json_object_new_string(wassup_react_id));
    json_object_object_add(request, "text",
                           json_object_new_string(entry->value));
    wassup_request_send(wassup_account, request);
}

struct wassup_react_build
{
    struct wassup_picker_entry *entries;
    size_t count;
    size_t capacity;
};

static void
wassup_react_add_emoji(const char *name, const char *unicode, void *data)
{
    struct wassup_react_build *build = data;
    struct wassup_picker_entry *entry;

    if (!build || build->count >= build->capacity || !unicode || !unicode[0])
        return;
    entry = &build->entries[build->count++];
    snprintf(entry->label, sizeof(entry->label), "%s :%s:", unicode, name);
    snprintf(entry->sublabel, sizeof(entry->sublabel), ":%s:", name);
    snprintf(entry->value, sizeof(entry->value), "%s", unicode);
    entry->selectable = 1;
    wassup_utf8_trim(entry->label);
    wassup_utf8_trim(entry->sublabel);
}

static void
wassup_react_target_cb(const struct wassup_picker_entry *entry, void *data)
{
    static const char *emojis[] = {
        "👍", "❤️", "😂", "😮", "😢", "🙏", "🔥", "👎",
    };
    struct wassup_react_build build;
    size_t i;

    (void)data;
    if (!entry || !entry->value[0])
        return;
    snprintf(wassup_react_id, sizeof(wassup_react_id), "%s", entry->value);
    memset(&build, 0, sizeof(build));
    /* Common reactions come first, then every weemoji name in order,
     * searchable by typing in the picker. */
    build.capacity = sizeof(emojis) / sizeof(emojis[0]) +
                     (size_t)wassup_emoji_count();
    build.entries = calloc(build.capacity, sizeof(*build.entries));
    if (!build.entries)
        return;
    for (i = 0; i < sizeof(emojis) / sizeof(emojis[0]); i++)
    {
        struct wassup_picker_entry *action = &build.entries[build.count++];

        snprintf(action->label, sizeof(action->label), "%s", emojis[i]);
        snprintf(action->sublabel, sizeof(action->sublabel), "common");
        snprintf(action->value, sizeof(action->value), "%s", emojis[i]);
        action->selectable = 1;
    }
    wassup_emoji_foreach(&wassup_react_add_emoji, &build);
    wassup_picker_open("react", "React (type to search)", build.entries,
                       build.count, &wassup_react_emoji_cb, NULL, NULL);
    free(build.entries);
}

static int wassup_contacts_add_mode;
static char wassup_add_chat[256];

static void
wassup_add_contact_cb(const struct wassup_picker_entry *entry, void *data)
{
    struct json_object *request;
    struct json_object *participants;

    (void)data;
    if (!entry || !entry->value[0] || !wassup_add_chat[0])
        return;
    request = wassup_request_new(wassup_account, "add");
    if (!request)
        return;
    json_object_object_add(request, "chat",
                           json_object_new_string(wassup_add_chat));
    participants = json_object_new_array();
    if (participants)
    {
        json_object_array_add(participants,
                              json_object_new_string(entry->value));
        json_object_object_add(request, "participants", participants);
    }
    wassup_request_send(wassup_account, request);
    wassup_printf("%sadding %s to the group", weechat_prefix("network"),
                  entry->label);
}

static void
wassup_handle_response(struct json_object *obj)
{
    const char *cmd = wassup_jstr(obj, "cmd");
    const char *error = wassup_jstr(obj, "error");
    int ok = wassup_jbool(obj, "ok");

    if (!ok)
    {
        if (cmd && (strcmp(cmd, "send") == 0 ||
                    strcmp(cmd, "reply") == 0))
        {
            const char *jid = wassup_jstr(obj, "chat");
            struct t_wassup_chat *chat =
                jid ? wassup_chat_search(wassup_account, jid) : NULL;

            if (chat && chat->buffer)
                weechat_printf(chat->buffer, "%sweewassup: send failed: %s",
                               weechat_prefix("error"),
                               (error && error[0]) ? error : "unknown error");
        }
        /* History preview downloads are best-effort background work
         * (mock mode, expired keys, offline): never report failures. */
        if (!(cmd && strcmp(cmd, "downloadmedia") == 0))
            wassup_error("%s failed: %s", cmd ? cmd : "request",
                         (error && error[0]) ? error : "unknown error");
        if (cmd && strcmp(cmd, "history") == 0)
        {
            struct t_wassup_chat *chat =
                wassup_chat_search(wassup_account, wassup_jstr(obj, "chat"));

            if (chat)
                chat->history_pending = 0;
        }
        if (cmd && strcmp(cmd, "resync") == 0 && wassup_account)
        {
            struct t_wassup_chat *chat = wassup_account->resync_jid
                ? wassup_chat_search(wassup_account,
                                     wassup_account->resync_jid)
                : NULL;
            if (chat)
                chat->resync_sent = 0;
            free(wassup_account->resync_jid);
            wassup_account->resync_jid = NULL;
        }
        return;
    }
    if (!cmd)
        return;

    if (strcmp(cmd, "login") == 0 || strcmp(cmd, "reconnect") == 0)
    {
        const char *state = wassup_jstr(obj, "state");
        const char *me = wassup_jstr(obj, "me");

        /* "connecting" is transient; ask for the settled state. */
        if (state && strcmp(state, "connecting") == 0)
        {
            struct json_object *status =
                wassup_request_new(wassup_account, "status");
            if (status)
                wassup_request_send(wassup_account, status);
        }
        else if (state)
        {
            wassup_account_set_state(state, me, NULL);
        }
    }
    else if (strcmp(cmd, "logout") == 0)
    {
        wassup_printf("%sWhatsApp session removed", weechat_prefix("network"));
    }
    else if (strcmp(cmd, "pair") == 0)
    {
        wassup_printf("%sPairing code requested", weechat_prefix("network"));
    }
    else if (strcmp(cmd, "disconnect") == 0)
    {
        wassup_printf("%sWhatsApp disconnected", weechat_prefix("network"));
    }
    else if (strcmp(cmd, "status") == 0)
    {
        const char *state = wassup_jstr(obj, "state");
        const char *me = wassup_jstr(obj, "me");
        long long chats = wassup_jll(obj, "chats_count", 0);
        long long messages = wassup_jll(obj, "messages_count", 0);

        wassup_account_set_state(state, me, NULL);
        wassup_printf("%sstate=%s  me=%s  chats=%lld  messages=%lld",
                      weechat_prefix("network"),
                      state ? state : "?",
                      (me && me[0]) ? me : "-",
                      chats, messages);
    }
    else if (strcmp(cmd, "chats") == 0)
    {
        struct json_object *chats = NULL;
        if (json_object_object_get_ex(obj, "chats", &chats))
        {
            size_t i, size = json_object_array_length(chats);
            for (i = 0; i < size; i++)
                wassup_handle_chat(json_object_array_get_idx(chats, i));
            if (wassup_chats_print_pending)
                wassup_print_chat_list(chats);
        }
        wassup_chats_print_pending = 0;
    }
    else if (strcmp(cmd, "names") == 0)
    {
        wassup_printf("%supdated %lld chat name%s", weechat_prefix("network"),
                      wassup_jll(obj, "updated", 0),
                      wassup_jll(obj, "updated", 0) == 1 ? "" : "s");
    }
    else if (strcmp(cmd, "syncstate") == 0)
    {
        wassup_printf("%schat app-state sync complete",
                      weechat_prefix("network"));
    }
    else if (strcmp(cmd, "history") == 0)
    {
        wassup_handle_history(obj, wassup_jstr(obj, "chat"));
    }
    else if (strcmp(cmd, "search") == 0)
    {
        struct json_object *messages = NULL;

        if (json_object_object_get_ex(obj, "messages", &messages) &&
            json_object_is_type(messages, json_type_array))
        {
            size_t i, size = json_object_array_length(messages);

            if (size == 0)
            {
                wassup_printf("%sno matches", weechat_prefix("network"));
            }
            else
            {
                struct wassup_picker_entry *entries =
                    calloc(size, sizeof(*entries));
                char title[256];
                size_t count = 0;

                if (!entries)
                {
                    wassup_error("out of memory building search picker");
                    return;
                }
                for (i = 0; i < size && count < 200; i++)
                {
                    struct json_object *m =
                        json_object_array_get_idx(messages, i);
                    const char *jid = wassup_jstr(m, "chat");
                    const char *chat_name = wassup_jstr(m, "chat_name");
                    const char *sender_name = wassup_jstr(m, "sender_name");
                    const char *text = wassup_jstr(m, "text");
                    long long ts = wassup_jll(m, "ts", 0);
                    int from_me = wassup_jbool(m, "from_me");
                    char when[32] = "";
                    char display[128];
                    char sender[128];
                    struct wassup_picker_entry *entry = &entries[count];

                    if (!jid || !jid[0])
                        continue;
                    if (ts > 0)
                    {
                        time_t t = (time_t)ts;
                        struct tm tm;

                        localtime_r(&t, &tm);
                        strftime(when, sizeof(when), "%Y-%m-%d %H:%M", &tm);
                    }
                    snprintf(display, sizeof(display), "%s",
                             (chat_name && chat_name[0])
                                 ? chat_name : jid);
                    snprintf(sender, sizeof(sender), "%s",
                             from_me ? "me"
                                     : ((sender_name && sender_name[0])
                                            ? sender_name : "unknown"));
                    snprintf(entry->label, sizeof(entry->label), "%s: %s",
                             sender, text ? text : "");
                    snprintf(entry->sublabel, sizeof(entry->sublabel),
                             "%s  %s", display, when);
                    snprintf(entry->value, sizeof(entry->value), "%s", jid);
                    entry->selectable = 1;
                    wassup_sanitize_text(entry->label);
                    wassup_sanitize_text(entry->sublabel);
                    wassup_utf8_trim(entry->label);
                    wassup_utf8_trim(entry->sublabel);
                    count++;
                }
                snprintf(title, sizeof(title), "Search: %s",
                         wassup_jstr(obj, "name") ? wassup_jstr(obj, "name")
                                                  : "");
                if (!wassup_picker_open("search", title, entries, count,
                                        &wassup_search_select_cb, NULL, NULL))
                    wassup_error("could not open the search picker");
                free(entries);
            }
        }
    }
    else if (strcmp(cmd, "replytargets") == 0)
    {
        struct json_object *messages = NULL;

        if (json_object_object_get_ex(obj, "messages", &messages) &&
            json_object_is_type(messages, json_type_array))
        {
            size_t i, size = json_object_array_length(messages);
            const char *chat_jid = wassup_jstr(obj, "chat");

            if (size == 0)
            {
                wassup_printf("%sno messages to reply to",
                              weechat_prefix("network"));
            }
            else
            {
                struct wassup_picker_entry *entries =
                    calloc(size, sizeof(*entries));
                size_t count = 0;

                if (!entries)
                {
                    wassup_error("out of memory building reply picker");
                    return;
                }
                snprintf(wassup_picker_chat, sizeof(wassup_picker_chat),
                         "%s", chat_jid ? chat_jid : "");
                for (i = size; i > 0 && count < 20; i--)
                {
                    struct json_object *m =
                        json_object_array_get_idx(messages, i - 1);
                    const char *id = wassup_jstr(m, "id");
                    const char *sender = wassup_jstr(m, "sender");
                    const char *sender_name = wassup_jstr(m, "sender_name");
                    const char *text = wassup_jstr(m, "text");
                    long long ts = wassup_jll(m, "ts", 0);
                    int from_me = wassup_jbool(m, "from_me");
                    struct wassup_picker_entry *entry = &entries[count];
                    char when[32] = "";

                    if (!id || !id[0] || !text || !text[0])
                        continue;
                    if (ts > 0)
                    {
                        time_t t = (time_t)ts;
                        struct tm tm;

                        localtime_r(&t, &tm);
                        strftime(when, sizeof(when), "%Y-%m-%d %H:%M", &tm);
                    }
                    snprintf(entry->label, sizeof(entry->label), "%s: %s",
                             from_me ? "me"
                                     : ((sender_name && sender_name[0])
                                            ? sender_name : "unknown"),
                             text);
                    snprintf(entry->sublabel, sizeof(entry->sublabel), "%s",
                             when);
                    snprintf(entry->value, sizeof(entry->value), "%s", id);
                    snprintf(entry->aux, sizeof(entry->aux), "%s",
                             sender ? sender : "");
                    entry->selectable = 1;
                    wassup_sanitize_text(entry->label);
                    wassup_utf8_trim(entry->label);
                    count++;
                }
                if (count == 0 ||
                    !wassup_picker_open("reply", "Reply to a message",
                                        entries, count,
                                        &wassup_reply_target_cb, NULL, NULL))
                    wassup_error("no messages available for the reply picker");
                free(entries);
            }
        }
    }
    else if (strcmp(cmd, "members") == 0)
    {
        struct json_object *members = NULL;

        if (json_object_object_get_ex(obj, "members", &members) &&
            json_object_is_type(members, json_type_array))
        {
            size_t i, size = json_object_array_length(members);
            const char *chat_jid = wassup_jstr(obj, "chat");

            if (size == 0)
            {
                wassup_printf("%sno members returned",
                              weechat_prefix("network"));
            }
            else
            {
                struct wassup_picker_entry *entries =
                    calloc(size, sizeof(*entries));
                size_t count = 0;

                if (!entries)
                {
                    wassup_error("out of memory building members picker");
                    return;
                }
                snprintf(wassup_member_chat, sizeof(wassup_member_chat), "%s",
                         chat_jid ? chat_jid : "");
                for (i = 0; i < size && count < 500; i++)
                {
                    struct json_object *m =
                        json_object_array_get_idx(members, i);
                    const char *jid = wassup_jstr(m, "jid");
                    const char *name = wassup_jstr(m, "name");
                    const char *role = wassup_jstr(m, "role");
                    int me = wassup_jbool(m, "me");
                    struct wassup_picker_entry *entry = &entries[count];
                    const char *role_text = "member";

                    if (!jid || !jid[0])
                        continue;
                    if (role && strcmp(role, "super") == 0)
                        role_text = "owner";
                    else if (role && strcmp(role, "admin") == 0)
                        role_text = "admin";
                    snprintf(entry->label, sizeof(entry->label), "%s",
                             (name && name[0]) ? name : jid);
                    snprintf(entry->sublabel, sizeof(entry->sublabel),
                             "%s%s  %s", role_text, me ? " (you)" : "", jid);
                    snprintf(entry->value, sizeof(entry->value), "%s", jid);
                    snprintf(entry->aux, sizeof(entry->aux), "%s",
                             role ? role : "member");
                    entry->value_int = me;
                    entry->selectable = 1;
                    wassup_participants_add(jid, name);
                    wassup_sanitize_text(entry->label);
                    wassup_sanitize_text(entry->sublabel);
                    wassup_utf8_trim(entry->label);
                    wassup_utf8_trim(entry->sublabel);
                    count++;
                }
                if (!wassup_picker_open("members", "Group members", entries,
                                        count, &wassup_member_select_cb, NULL,
                                        NULL))
                    wassup_error("could not open the members picker");
                free(entries);
            }
        }
    }
    else if (strcmp(cmd, "ownmessages") == 0)
    {
        struct json_object *messages = NULL;

        if (json_object_object_get_ex(obj, "messages", &messages) &&
            json_object_is_type(messages, json_type_array))
        {
            size_t i, size = json_object_array_length(messages);
            const char *chat_jid = wassup_jstr(obj, "chat");

            if (size == 0)
            {
                wassup_printf("%sno sent messages to delete",
                              weechat_prefix("network"));
            }
            else
            {
                struct wassup_picker_entry *entries =
                    calloc(size, sizeof(*entries));
                size_t count = 0;

                if (!entries)
                {
                    wassup_error("out of memory building delete picker");
                    return;
                }
                snprintf(wassup_delete_chat, sizeof(wassup_delete_chat), "%s",
                         chat_jid ? chat_jid : "");
                for (i = size; i > 0 && count < 20; i--)
                {
                    struct json_object *m =
                        json_object_array_get_idx(messages, i - 1);
                    const char *id = wassup_jstr(m, "id");
                    const char *text = wassup_jstr(m, "text");
                    long long ts = wassup_jll(m, "ts", 0);
                    struct wassup_picker_entry *entry = &entries[count];
                    char when[32] = "";

                    if (!id || !id[0] || !text || !text[0])
                        continue;
                    if (ts > 0)
                    {
                        time_t t = (time_t)ts;
                        struct tm tm;

                        localtime_r(&t, &tm);
                        strftime(when, sizeof(when), "%Y-%m-%d %H:%M", &tm);
                    }
                    snprintf(entry->label, sizeof(entry->label), "%s", text);
                    snprintf(entry->sublabel, sizeof(entry->sublabel), "%s",
                             when);
                    snprintf(entry->value, sizeof(entry->value), "%s", id);
                    entry->selectable = 1;
                    wassup_sanitize_text(entry->label);
                    wassup_utf8_trim(entry->label);
                    count++;
                }
                if (count == 0 ||
                    !wassup_picker_open("delete", "Delete a message", entries,
                                        count, &wassup_delete_select_cb, NULL,
                                        NULL))
                    wassup_error("no messages available for the delete picker");
                free(entries);
            }
        }
    }
    else if (strcmp(cmd, "forward") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);

        wassup_printf("%sforwarded message to %s", weechat_prefix("network"),
                      chat ? ((chat->name && chat->name[0]) ? chat->name
                                                           : chat->jid)
                           : (jid ? jid : "chat"));
    }
    else if (strcmp(cmd, "contacts") == 0)
    {
        struct json_object *contacts = NULL;

        if (json_object_object_get_ex(obj, "contacts", &contacts) &&
            json_object_is_type(contacts, json_type_array))
        {
            size_t i, size = json_object_array_length(contacts);
            struct wassup_picker_entry *entries =
                calloc(size, sizeof(*entries));
            size_t count = 0;

            if (!entries)
            {
                wassup_error("out of memory building contacts picker");
                return;
            }
            for (i = 0; i < size && count < 500; i++)
            {
                struct json_object *c = json_object_array_get_idx(contacts, i);
                const char *jid = wassup_jstr(c, "jid");
                const char *name = wassup_jstr(c, "name");
                int business = wassup_jbool(c, "business");
                struct wassup_picker_entry *entry = &entries[count];

                if (!jid || !jid[0])
                    continue;
                snprintf(entry->label, sizeof(entry->label), "%s",
                         (name && name[0]) ? name : jid);
                snprintf(entry->sublabel, sizeof(entry->sublabel), "%s%s",
                         business ? "business  " : "", jid);
                snprintf(entry->value, sizeof(entry->value), "%s", jid);
                entry->selectable = 1;
                wassup_sanitize_text(entry->label);
                wassup_sanitize_text(entry->sublabel);
                wassup_utf8_trim(entry->label);
                wassup_utf8_trim(entry->sublabel);
                count++;
            }
            if (count == 0)
                wassup_printf("%sno contacts found", weechat_prefix("network"));
            else if (!wassup_picker_open(
                         "contacts",
                         wassup_contacts_add_mode ? "Add a group member"
                                                  : "Start a chat",
                         entries, count,
                         wassup_contacts_add_mode ? &wassup_add_contact_cb
                                                  : &wassup_open_select_cb,
                         NULL, NULL))
                wassup_error("could not open the contacts picker");
            free(entries);
        }
    }
    else if (strcmp(cmd, "export") == 0)
    {
        const char *path = wassup_jstr(obj, "name");

        wassup_printf("%sexported chat to %s", weechat_prefix("network"),
                      (path && path[0]) ? path : "?");
    }
    else if (strcmp(cmd, "invite") == 0)
    {
        const char *link = wassup_jstr(obj, "name");

        wassup_printf("%sgroup invite link: %s", weechat_prefix("network"),
                      (link && link[0]) ? link : "?");
    }
    else if (strcmp(cmd, "info") == 0)
    {
        struct json_object *info = NULL;

        if (json_object_object_get_ex(obj, "info", &info) &&
            json_object_is_type(info, json_type_object))
        {
            const char *jid = wassup_jstr(info, "jid");
            const char *name = wassup_jstr(info, "name");
            const char *kind = wassup_jstr(info, "kind");
            const char *expires = wassup_jstr(info, "expires");
            long long ts = wassup_jll(info, "last_ts", 0);
            long long members = wassup_jll(info, "members", 0);
            long long admins = wassup_jll(info, "admins", 0);
            int unread = (int)wassup_jll(info, "unread", 0);
            int muted = wassup_jbool(info, "muted");
            int archived = wassup_jbool(info, "archived");
            int pinned = wassup_jbool(info, "pinned");
            int announce = wassup_jbool(info, "announce");
            int locked = wassup_jbool(info, "locked");
            const char *description = wassup_jstr(info, "description");
            char when[32] = "";

            if (ts > 0)
            {
                time_t t = (time_t)ts;
                struct tm tm;

                localtime_r(&t, &tm);
                strftime(when, sizeof(when), "%Y-%m-%d %H:%M", &tm);
            }
            wassup_printf("%schat %s (%s)", weechat_prefix("network"),
                          (name && name[0]) ? name : (jid ? jid : "?"),
                          (jid && jid[0]) ? jid : "?");
            wassup_printf("  type=%s  unread=%d  last=%s",
                          (kind && kind[0]) ? kind : "dm", unread,
                          when[0] ? when : "-");
            wassup_printf("  muted=%s  archived=%s  pinned=%s  "
                          "disappearing=%s",
                          muted ? "yes" : "no", archived ? "yes" : "no",
                          pinned ? "yes" : "no",
                          (expires && expires[0]) ? expires : "off");
            if (kind && strcmp(kind, "group") == 0)
                wassup_printf("  members=%lld  admins=%lld  announce=%s  "
                              "locked=%s",
                              members, admins, announce ? "yes" : "no",
                              locked ? "yes" : "no");
            if (description && description[0])
                wassup_printf("  description: %s", description);
        }
    }
    else if (strcmp(cmd, "polltargets") == 0)
    {
        struct json_object *polls = NULL;

        if (json_object_object_get_ex(obj, "polls", &polls) &&
            json_object_is_type(polls, json_type_array))
        {
            size_t i, size = json_object_array_length(polls);
            const char *chat_jid = wassup_jstr(obj, "chat");

            if (size == 0)
            {
                wassup_printf("%sno polls in this chat",
                              weechat_prefix("network"));
            }
            else
            {
                struct wassup_picker_entry *entries =
                    calloc(size, sizeof(*entries));
                size_t count = 0;

                if (!entries)
                {
                    wassup_error("out of memory building poll picker");
                    return;
                }
                snprintf(wassup_poll_chat, sizeof(wassup_poll_chat), "%s",
                         chat_jid ? chat_jid : "");
                for (i = 0; i < size && count < 20; i++)
                {
                    struct json_object *p =
                        json_object_array_get_idx(polls, i);
                    const char *id = wassup_jstr(p, "id");
                    const char *name = wassup_jstr(p, "poll_name");
                    const char *text = wassup_jstr(p, "text");
                    struct json_object *opts = NULL;
                    struct wassup_picker_entry *entry = &entries[count];
                    size_t used = 0;

                    if (!id || !id[0])
                        continue;
                    snprintf(entry->label, sizeof(entry->label), "%s",
                             (name && name[0]) ? name
                                                : (text ? text : "poll"));
                    snprintf(entry->value, sizeof(entry->value), "%s", id);
                    entry->aux[0] = '\0';
                    if (json_object_object_get_ex(p, "options", &opts) &&
                        json_object_is_type(opts, json_type_array))
                    {
                        size_t j, n = json_object_array_length(opts);

                        for (j = 0; j < n; j++)
                        {
                            const char *opt =
                                json_object_array_get_idx(opts, j) &&
                                        json_object_is_type(
                                            json_object_array_get_idx(opts, j),
                                            json_type_string)
                                    ? json_object_get_string(
                                          json_object_array_get_idx(opts, j))
                                    : NULL;
                            int written;

                            if (!opt)
                                continue;
                            written = snprintf(entry->aux + used,
                                               sizeof(entry->aux) - used,
                                               "%s%s", used ? "," : "", opt);
                            if (written < 0)
                                break;
                            used += (size_t)written;
                        }
                    }
                    snprintf(entry->sublabel, sizeof(entry->sublabel),
                             "%.191s", entry->aux);
                    entry->value_int =
                        (int)wassup_jll(p, "max_selections", 1);
                    entry->selectable = 1;
                    wassup_sanitize_text(entry->label);
                    wassup_utf8_trim(entry->label);
                    count++;
                }
                if (count == 0 ||
                    !wassup_picker_open("poll", "Vote in a poll", entries,
                                        count, &wassup_poll_select_cb, NULL,
                                        NULL))
                    wassup_error("no polls available for the vote picker");
                free(entries);
            }
        }
    }
    else if (strcmp(cmd, "startargets") == 0 ||
             strcmp(cmd, "keeptargets") == 0)
    {
        struct json_object *messages = NULL;

        if (json_object_object_get_ex(obj, "messages", &messages) &&
            json_object_is_type(messages, json_type_array))
        {
            size_t i, size = json_object_array_length(messages);
            const char *chat_jid = wassup_jstr(obj, "chat");
            struct wassup_picker_entry *entries =
                calloc(size ? size : 1, sizeof(*entries));
            size_t count = 0;

            if (!entries)
            {
                wassup_error("out of memory building picker");
                return;
            }
            snprintf(wassup_flag_chat, sizeof(wassup_flag_chat), "%s",
                     chat_jid ? chat_jid : "");
            for (i = 0; i < size && count < 20; i++)
            {
                struct json_object *m =
                    json_object_array_get_idx(messages, i);
                const char *id = wassup_jstr(m, "id");
                const char *sender_name = wassup_jstr(m, "sender_name");
                const char *text = wassup_jstr(m, "text");
                struct wassup_picker_entry *entry;

                if (!id || !id[0] || !text || !text[0])
                    continue;
                entry = &entries[count++];
                snprintf(entry->label, sizeof(entry->label), "%s: %s",
                         wassup_jbool(m, "from_me")
                             ? "me"
                             : ((sender_name && sender_name[0]) ? sender_name
                                                               : "unknown"),
                         text);
                snprintf(entry->value, sizeof(entry->value), "%s", id);
                entry->selectable = 1;
                wassup_sanitize_text(entry->label);
                wassup_utf8_trim(entry->label);
            }
            if (count == 0 ||
                !wassup_picker_open("flag", "Pick a message", entries, count,
                                    &wassup_flag_select_cb, NULL, NULL))
                wassup_error("no messages available for the picker");
            free(entries);
        }
    }
    else if (strcmp(cmd, "starred") == 0 || strcmp(cmd, "kept") == 0)
    {
        struct json_object *messages = NULL;

        if (json_object_object_get_ex(obj, "messages", &messages) &&
            json_object_is_type(messages, json_type_array))
        {
            size_t i, size = json_object_array_length(messages);
            struct wassup_picker_entry *entries =
                calloc(size ? size : 1, sizeof(*entries));
            size_t count = 0;

            if (!entries)
            {
                wassup_error("out of memory building picker");
                return;
            }
            for (i = 0; i < size && count < 50; i++)
            {
                struct json_object *m =
                    json_object_array_get_idx(messages, i);
                const char *chat_jid = wassup_jstr(m, "chat");
                const char *id = wassup_jstr(m, "id");
                const char *sender_name = wassup_jstr(m, "sender_name");
                const char *text = wassup_jstr(m, "text");
                struct wassup_picker_entry *entry;

                if (!chat_jid || !chat_jid[0] || !text || !text[0])
                    continue;
                entry = &entries[count++];
                snprintf(entry->label, sizeof(entry->label), "%s: %s",
                         (sender_name && sender_name[0]) ? sender_name
                                                         : "unknown",
                         text);
                snprintf(entry->sublabel, sizeof(entry->sublabel), "%s",
                         id ? id : "");
                snprintf(entry->value, sizeof(entry->value), "%s", chat_jid);
                entry->selectable = 1;
                wassup_sanitize_text(entry->label);
                wassup_utf8_trim(entry->label);
            }
            if (count == 0 ||
                !wassup_picker_open("flagged",
                                    strcmp(cmd, "starred") == 0
                                        ? "Starred messages"
                                        : "Kept messages",
                                    entries, count,
                                    &wassup_flagged_select_cb, NULL, NULL))
                wassup_error("no flagged messages in this chat");
            free(entries);
        }
    }
    else if (strcmp(cmd, "poll") == 0 || strcmp(cmd, "vote") == 0 ||
             strcmp(cmd, "star") == 0 || strcmp(cmd, "unstar") == 0 ||
             strcmp(cmd, "keep") == 0 || strcmp(cmd, "unkeep") == 0 ||
             strcmp(cmd, "pinchat") == 0 || strcmp(cmd, "unpinchat") == 0 ||
             strcmp(cmd, "groupset") == 0 || strcmp(cmd, "location") == 0 ||
             strcmp(cmd, "contact") == 0 || strcmp(cmd, "sticker") == 0 ||
             strcmp(cmd, "upload_cancel") == 0)
    {
        wassup_printf("%s%s requested", weechat_prefix("network"), cmd);
    }
    else if (strcmp(cmd, "pin") == 0 || strcmp(cmd, "unpin") == 0)
    {
        wassup_printf("%s%s requested", weechat_prefix("network"),
                      strcmp(cmd, "pin") == 0 ? "pin" : "unpin");
    }
    else if (strcmp(cmd, "download") == 0)
    {
        wassup_printf("%smedia downloaded", weechat_prefix("network"));
    }
    else if (strcmp(cmd, "edit") == 0)
    {
        wassup_printf("%smessage edited", weechat_prefix("network"));
    }
    else if (strcmp(cmd, "delete") == 0)
    {
        wassup_printf("%smessage deleted", weechat_prefix("network"));
    }
    else if (strcmp(cmd, "edittargets") == 0)
    {
        struct json_object *messages = NULL;

        if (json_object_object_get_ex(obj, "messages", &messages) &&
            json_object_is_type(messages, json_type_array))
        {
            size_t i, size = json_object_array_length(messages);
            const char *chat_jid = wassup_jstr(obj, "chat");

            if (size == 0)
            {
                wassup_printf("%sno sent text messages to edit",
                              weechat_prefix("network"));
            }
            else
            {
                struct wassup_picker_entry *entries =
                    calloc(size, sizeof(*entries));
                size_t count = 0;

                if (!entries)
                {
                    wassup_error("out of memory building edit picker");
                    return;
                }
                snprintf(wassup_edit_chat, sizeof(wassup_edit_chat), "%s",
                         chat_jid ? chat_jid : "");
                for (i = size; i > 0 && count < 20; i--)
                {
                    struct json_object *m =
                        json_object_array_get_idx(messages, i - 1);
                    const char *id = wassup_jstr(m, "id");
                    const char *text = wassup_jstr(m, "text");
                    long long ts = wassup_jll(m, "ts", 0);
                    struct wassup_picker_entry *entry = &entries[count];
                    char when[32] = "";

                    if (!id || !id[0] || !text || !text[0])
                        continue;
                    if (ts > 0)
                    {
                        time_t t = (time_t)ts;
                        struct tm tm;

                        localtime_r(&t, &tm);
                        strftime(when, sizeof(when), "%Y-%m-%d %H:%M", &tm);
                    }
                    snprintf(entry->label, sizeof(entry->label), "%s", text);
                    snprintf(entry->sublabel, sizeof(entry->sublabel), "%s",
                             when);
                    snprintf(entry->value, sizeof(entry->value), "%s", id);
                    entry->selectable = 1;
                    wassup_sanitize_text(entry->label);
                    wassup_utf8_trim(entry->label);
                    count++;
                }
                if (count == 0 ||
                    !wassup_picker_open("edit", "Edit a message", entries,
                                        count, &wassup_edit_select_cb, NULL,
                                        NULL))
                    wassup_error("no messages available for the edit picker");
                free(entries);
            }
        }
    }
    else if (strcmp(cmd, "forwardtargets") == 0)
    {
        struct json_object *messages = NULL;

        if (json_object_object_get_ex(obj, "messages", &messages) &&
            json_object_is_type(messages, json_type_array))
        {
            size_t i, size = json_object_array_length(messages);
            const char *chat_jid = wassup_jstr(obj, "chat");

            if (size == 0)
            {
                wassup_printf("%sno text messages to forward",
                              weechat_prefix("network"));
            }
            else
            {
                struct wassup_picker_entry *entries =
                    calloc(size, sizeof(*entries));
                size_t count = 0;

                if (!entries)
                {
                    wassup_error("out of memory building forward picker");
                    return;
                }
                snprintf(wassup_forward_source, sizeof(wassup_forward_source),
                         "%s", chat_jid ? chat_jid : "");
                for (i = size; i > 0 && count < 20; i--)
                {
                    struct json_object *m =
                        json_object_array_get_idx(messages, i - 1);
                    const char *id = wassup_jstr(m, "id");
                    const char *sender_name = wassup_jstr(m, "sender_name");
                    const char *text = wassup_jstr(m, "text");
                    long long ts = wassup_jll(m, "ts", 0);
                    int from_me = wassup_jbool(m, "from_me");
                    struct wassup_picker_entry *entry = &entries[count];
                    char when[32] = "";

                    if (!id || !id[0] || !text || !text[0])
                        continue;
                    if (ts > 0)
                    {
                        time_t t = (time_t)ts;
                        struct tm tm;

                        localtime_r(&t, &tm);
                        strftime(when, sizeof(when), "%Y-%m-%d %H:%M", &tm);
                    }
                    snprintf(entry->label, sizeof(entry->label), "%s: %s",
                             from_me ? "me"
                                     : ((sender_name && sender_name[0])
                                            ? sender_name : "unknown"),
                             text);
                    snprintf(entry->sublabel, sizeof(entry->sublabel), "%s",
                             when);
                    snprintf(entry->value, sizeof(entry->value), "%s", id);
                    entry->selectable = 1;
                    wassup_sanitize_text(entry->label);
                    wassup_utf8_trim(entry->label);
                    count++;
                }
                if (count == 0 ||
                    !wassup_picker_open("forward", "Forward a message",
                                        entries, count,
                                        &wassup_forward_msg_cb, NULL, NULL))
                    wassup_error("no messages available for the forward picker");
                free(entries);
            }
        }
    }
    else if (strcmp(cmd, "mediatargets") == 0)
    {
        struct json_object *messages = NULL;

        if (json_object_object_get_ex(obj, "messages", &messages) &&
            json_object_is_type(messages, json_type_array))
        {
            size_t i, size = json_object_array_length(messages);
            const char *chat_jid = wassup_jstr(obj, "chat");

            if (size == 0)
            {
                wassup_printf("%sno media waiting to be downloaded",
                              weechat_prefix("network"));
            }
            else
            {
                struct wassup_picker_entry *entries =
                    calloc(size, sizeof(*entries));
                size_t count = 0;

                if (!entries)
                {
                    wassup_error("out of memory building media picker");
                    return;
                }
                snprintf(wassup_download_chat, sizeof(wassup_download_chat),
                         "%s", chat_jid ? chat_jid : "");
                for (i = 0; i < size && count < 20; i++)
                {
                    struct json_object *m =
                        json_object_array_get_idx(messages, i);
                    const char *id = wassup_jstr(m, "id");
                    const char *text = wassup_jstr(m, "text");
                    const char *kind = wassup_jstr(m, "media_kind");
                    long long ts = wassup_jll(m, "ts", 0);
                    struct wassup_picker_entry *entry = &entries[count];
                    char when[32] = "";
                    char sub[64];

                    if (!id || !id[0] || !text || !text[0])
                        continue;
                    if (ts > 0)
                    {
                        time_t t = (time_t)ts;
                        struct tm tm;

                        localtime_r(&t, &tm);
                        strftime(when, sizeof(when), "%Y-%m-%d %H:%M", &tm);
                    }
                    snprintf(sub, sizeof(sub), "%s  %s",
                             (kind && kind[0]) ? kind : "media", when);
                    snprintf(entry->label, sizeof(entry->label), "%s", text);
                    snprintf(entry->sublabel, sizeof(entry->sublabel), "%s",
                             sub);
                    snprintf(entry->value, sizeof(entry->value), "%s", id);
                    entry->selectable = 1;
                    wassup_sanitize_text(entry->label);
                    wassup_sanitize_text(entry->sublabel);
                    wassup_utf8_trim(entry->label);
                    wassup_utf8_trim(entry->sublabel);
                    count++;
                }
                if (count == 0 ||
                    !wassup_picker_open("download", "Download media", entries,
                                        count, &wassup_download_select_cb,
                                        NULL, NULL))
                    wassup_error("no media available for the download picker");
                free(entries);
            }
        }
    }
    else if (strcmp(cmd, "reactiontargets") == 0)
    {
        struct json_object *messages = NULL;

        if (json_object_object_get_ex(obj, "messages", &messages) &&
            json_object_is_type(messages, json_type_array))
        {
            size_t i, size = json_object_array_length(messages);
            const char *chat_jid = wassup_jstr(obj, "chat");
            struct wassup_picker_entry *entries =
                calloc(size, sizeof(*entries));
            size_t count = 0;

            if (!entries)
            {
                wassup_error("out of memory building reaction picker");
                return;
            }
            snprintf(wassup_react_chat, sizeof(wassup_react_chat), "%s",
                     chat_jid ? chat_jid : "");
            for (i = size; i > 0 && count < 20; i--)
            {
                struct json_object *m =
                    json_object_array_get_idx(messages, i - 1);
                const char *id = wassup_jstr(m, "id");
                const char *sender_name = wassup_jstr(m, "sender_name");
                const char *text = wassup_jstr(m, "text");
                long long ts = wassup_jll(m, "ts", 0);
                int from_me = wassup_jbool(m, "from_me");
                struct wassup_picker_entry *entry = &entries[count];
                char when[32] = "";

                if (!id || !id[0] || !text || !text[0])
                    continue;
                if (ts > 0)
                {
                    time_t t = (time_t)ts;
                    struct tm tm;

                    localtime_r(&t, &tm);
                    strftime(when, sizeof(when), "%Y-%m-%d %H:%M", &tm);
                }
                snprintf(entry->label, sizeof(entry->label), "%s: %s",
                         from_me ? "me"
                                 : ((sender_name && sender_name[0])
                                        ? sender_name : "unknown"),
                         text);
                snprintf(entry->sublabel, sizeof(entry->sublabel), "%s", when);
                snprintf(entry->value, sizeof(entry->value), "%s", id);
                entry->selectable = 1;
                wassup_sanitize_text(entry->label);
                wassup_utf8_trim(entry->label);
                count++;
            }
            if (count == 0)
                wassup_printf("%sno messages available",
                              weechat_prefix("network"));
            else if (!wassup_picker_open("react-target", "React to a message",
                                         entries, count,
                                         &wassup_react_target_cb, NULL, NULL))
                wassup_error("could not open the reaction picker");
            free(entries);
        }
    }
    else if (strcmp(cmd, "pintargets") == 0)
    {
        struct json_object *messages = NULL;

        if (json_object_object_get_ex(obj, "messages", &messages) &&
            json_object_is_type(messages, json_type_array))
        {
            size_t i, size = json_object_array_length(messages);
            const char *chat_jid = wassup_jstr(obj, "chat");

            if (size == 0)
            {
                wassup_printf("%sno messages available",
                              weechat_prefix("network"));
            }
            else
            {
                struct wassup_picker_entry *entries =
                    calloc(size, sizeof(*entries));
                size_t count = 0;

                if (!entries)
                {
                    wassup_error("out of memory building pin picker");
                    return;
                }
                snprintf(wassup_pin_chat, sizeof(wassup_pin_chat), "%s",
                         chat_jid ? chat_jid : "");
                for (i = size; i > 0 && count < 20; i--)
                {
                    struct json_object *m =
                        json_object_array_get_idx(messages, i - 1);
                    const char *id = wassup_jstr(m, "id");
                    const char *sender_name = wassup_jstr(m, "sender_name");
                    const char *text = wassup_jstr(m, "text");
                    long long ts = wassup_jll(m, "ts", 0);
                    int from_me = wassup_jbool(m, "from_me");
                    struct wassup_picker_entry *entry = &entries[count];
                    char when[32] = "";

                    if (!id || !id[0] || !text || !text[0])
                        continue;
                    if (ts > 0)
                    {
                        time_t t = (time_t)ts;
                        struct tm tm;

                        localtime_r(&t, &tm);
                        strftime(when, sizeof(when), "%Y-%m-%d %H:%M", &tm);
                    }
                    snprintf(entry->label, sizeof(entry->label), "%s: %s",
                             from_me ? "me"
                                     : ((sender_name && sender_name[0])
                                            ? sender_name : "unknown"),
                             text);
                    snprintf(entry->sublabel, sizeof(entry->sublabel), "%s",
                             when);
                    snprintf(entry->value, sizeof(entry->value), "%s", id);
                    entry->selectable = 1;
                    wassup_sanitize_text(entry->label);
                    wassup_utf8_trim(entry->label);
                    count++;
                }
                if (count == 0 ||
                    !wassup_picker_open(wassup_pin_action ? "pin" : "unpin",
                                        wassup_pin_action
                                            ? "Pin a message"
                                            : "Unpin a message",
                                        entries, count,
                                        &wassup_pin_select_cb, NULL, NULL))
                    wassup_error("no messages available for the pin picker");
                free(entries);
            }
        }
    }
    else if (strcmp(cmd, "resync") == 0)
    {
        const char *jid = wassup_account->resync_jid;
        struct t_wassup_chat *chat = jid
            ? wassup_chat_search(wassup_account, jid) : NULL;

        if (chat && chat->buffer)
        {
            weechat_buffer_clear(chat->buffer);
            chat->history_loaded = 0;
            chat->history_pending = 0;
            chat->needs_sync = 0;
            chat->resync_sent = 0;
            wassup_chat_request_history(chat, 0);
            wassup_printf("%shistory refreshed for %s",
                          weechat_prefix("network"),
                          (chat->name && chat->name[0]) ? chat->name : chat->jid);
        }
        else if (chat)
        {
            chat->needs_sync = 0;
            chat->resync_sent = 0;
        }
        free(wassup_account->resync_jid);
        wassup_account->resync_jid = NULL;
    }
    else if (strcmp(cmd, "reparse") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        long long updated = wassup_jll(obj, "updated", 0);
        struct t_wassup_chat *chat = (jid && jid[0])
            ? wassup_chat_search(wassup_account, jid) : NULL;

        wassup_printf("%sreparsed %lld message%s from stored protobufs",
                      weechat_prefix("network"), updated,
                      updated == 1 ? "" : "s");
        if (chat && chat->buffer)
        {
            weechat_buffer_clear(chat->buffer);
            chat->history_loaded = 0;
            chat->history_pending = 0;
            wassup_chat_request_history(chat, 0);
        }
    }
    else if (strcmp(cmd, "join") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");

        if (jid && jid[0])
        {
            struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);

            wassup_printf("%sjoined/requested group %s",
                          weechat_prefix("network"),
                          chat ? ((chat->name && chat->name[0]) ? chat->name
                                                               : chat->jid)
                               : jid);
            wassup_chat_ensure(wassup_account, jid, chat ? chat->name : NULL,
                               "group", 1);
            wassup_cmd_open(jid);
        }
    }
    else if (strcmp(cmd, "follow") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        const char *name = wassup_jstr(obj, "name");

        if (jid && jid[0])
        {
            wassup_chat_ensure(wassup_account, jid, name, "channel", 1);
            wassup_printf("%sfollowing channel %s (%s)",
                          weechat_prefix("network"),
                          (name && name[0]) ? name : jid, jid);
            wassup_cmd_open(jid);
        }
    }
    else if (strcmp(cmd, "unfollow") == 0)
    {
        const char *name = wassup_jstr(obj, "name");
        const char *jid = wassup_jstr(obj, "chat");

        wassup_printf("%sunfollowed channel %s", weechat_prefix("network"),
                      (name && name[0]) ? name : (jid ? jid : "?"));
    }
    else if (strcmp(cmd, "create") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        const char *name = wassup_jstr(obj, "name");

        if (jid && jid[0])
        {
            wassup_chat_ensure(wassup_account, jid, name, "group", 1);
            wassup_printf("%screated group %s (%s)", weechat_prefix("network"),
                          (name && name[0]) ? name : jid, jid);
            wassup_cmd_open(jid);
        }
    }
    else if (strcmp(cmd, "add") == 0 || strcmp(cmd, "remove") == 0 ||
             strcmp(cmd, "promote") == 0 || strcmp(cmd, "demote") == 0)
    {
        long long updated = wassup_jll(obj, "updated", 0);

        wassup_printf("%s%s: updated %lld participant%s",
                      weechat_prefix("network"), cmd, updated,
                      updated == 1 ? "" : "s");
    }
    else if (strcmp(cmd, "leave") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);

        wassup_printf("%sleft %s", weechat_prefix("network"),
                      chat ? ((chat->name && chat->name[0]) ? chat->name
                                                           : chat->jid)
                           : (jid ? jid : "group"));
    }
    else if (strcmp(cmd, "clear") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);

        wassup_printf("%scleared local history for %s",
                      weechat_prefix("network"),
                      chat ? ((chat->name && chat->name[0]) ? chat->name
                                                           : chat->jid)
                           : (jid ? jid : "chat"));
    }
    else if (strcmp(cmd, "forget") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");

        wassup_printf("%sforgot local history for %s",
                      weechat_prefix("network"), jid ? jid : "chat");
    }
    else if (strcmp(cmd, "mute") == 0 || strcmp(cmd, "unmute") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        const char *name = wassup_jstr(obj, "name");
        struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);
        const char *display = chat
            ? ((chat->name && chat->name[0]) ? chat->name : chat->jid)
            : (jid ? jid : "chat");

        if (strcmp(cmd, "mute") == 0)
            wassup_printf("%smuted %s for %s", weechat_prefix("network"),
                          display, (name && name[0]) ? name : "8h");
        else
            wassup_printf("%sunmuted %s", weechat_prefix("network"), display);
    }
    else if (strcmp(cmd, "archive") == 0 || strcmp(cmd, "unarchive") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);
        const char *display = chat
            ? ((chat->name && chat->name[0]) ? chat->name : chat->jid)
            : (jid ? jid : "chat");

        wassup_printf("%s%s %s", weechat_prefix("network"),
                      strcmp(cmd, "archive") == 0 ? "archived" : "unarchived",
                      display);
    }
    else if (strcmp(cmd, "expire") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        const char *name = wassup_jstr(obj, "name");
        struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);

        wassup_printf("%sdisappearing messages in %s: %s",
                      weechat_prefix("network"),
                      chat ? ((chat->name && chat->name[0]) ? chat->name
                                                           : chat->jid)
                           : (jid ? jid : "chat"),
                      (name && name[0]) ? name : "off");
    }
    else if (strcmp(cmd, "version") == 0)
    {
        const char *version = wassup_jstr(obj, "version");
        wassup_printf("%splugin %s, daemon %s", weechat_prefix("network"),
                      WEEWASSUP_VERSION, version ? version : "?");
    }
    /* send/read/ping are silent when successful */
}

static void
wassup_handle_event(struct json_object *obj, const char *event)
{
    if (strcmp(event, "status") == 0)
    {
        wassup_account_set_state(wassup_jstr(obj, "state"),
                                 wassup_jstr(obj, "me"),
                                 wassup_jstr(obj, "reason"));
        if (wassup_account &&
            strcmp(wassup_account->state ? wassup_account->state : "", "connected") == 0)
        {
            struct json_object *request =
                wassup_request_new(wassup_account, "chats");
            if (request)
                wassup_request_send(wassup_account, request);
        }
    }
    else if (strcmp(event, "qr") == 0)
    {
        struct json_object *lines = NULL;
        size_t i, size;
        int expires = (int)wassup_jll(obj, "expires", 0);

        wassup_printf("%sScan with WhatsApp -> Linked devices -> Link a device%s",
                      weechat_color("yellow"), weechat_color("reset"));
        if (expires > 0)
            wassup_printf("   (this code expires in %d seconds)", expires);
        if (json_object_object_get_ex(obj, "lines", &lines))
        {
            size = json_object_array_length(lines);
            for (i = 0; i < size; i++)
            {
                struct json_object *line = json_object_array_get_idx(lines, i);
                if (json_object_is_type(line, json_type_string))
                {
                    weechat_printf_date_tags(wassup_account->server_buffer, 0,
                                             "no_log,no_highlight,no_notify",
                                             "%s", json_object_get_string(line));
                }
            }
        }
        wassup_printf("%sQR refreshes automatically; scan any visible code.",
                      weechat_color("darkgray"));
    }
    else if (strcmp(event, "paircode") == 0)
    {
        const char *code = wassup_jstr(obj, "code");
        wassup_printf("%sPairing code: %s%s%s", weechat_prefix("network"),
                      weechat_color("bold"), code ? code : "?",
                      weechat_color("reset"));
    }
    else if (strcmp(event, "chat") == 0)
    {
        wassup_handle_chat(obj);
    }
    else if (strcmp(event, "message") == 0)
    {
        wassup_dispatch_message(obj);
    }
    else if (strcmp(event, "reactions") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        const char *id = wassup_jstr(obj, "id");
        const char *reactions = wassup_jstr(obj, "reactions");
        struct t_wassup_chat *chat =
            wassup_chat_search(wassup_account, jid);

        if (wassup_pending_messages && jid && id)
        {
            size_t i;

            for (i = 0; i < json_object_array_length(wassup_pending_messages); i++)
            {
                struct json_object *pending =
                    json_object_array_get_idx(wassup_pending_messages, i);
                const char *pending_chat = wassup_jstr(pending, "chat");
                const char *pending_id = wassup_jstr(pending, "id");

                if (pending_chat && pending_id && strcmp(pending_chat, jid) == 0 &&
                    strcmp(pending_id, id) == 0)
                    json_object_object_add(pending, "reactions",
                                           json_object_new_string(reactions ? reactions : ""));
            }
        }
        wassup_chat_update_reactions(chat, id, wassup_jstr(obj, "text"), reactions);
    }
    else if (strcmp(event, "media") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        const char *path = wassup_jstr(obj, "path");
        const char *mime = wassup_jstr(obj, "mime");
        const char *name = wassup_jstr(obj, "name");
        long long size = wassup_jll(obj, "size", 0);
        struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);

        if (chat && chat->buffer && path && path[0])
            wassup_chat_print_media(chat, path, mime, name, size);
    }
    else if (strcmp(event, "history") == 0)
    {
        wassup_handle_history(obj, NULL);
    }
    else if (strcmp(event, "sync") == 0)
    {
        long long chats = wassup_jll(obj, "chats", 0);
        long long messages = wassup_jll(obj, "messages", 0);
        wassup_printf("%sHistory sync: %lld new message%s across %lld chat%s",
                      weechat_prefix("network"), messages,
                      messages == 1 ? "" : "s", chats,
                      chats == 1 ? "" : "s");
    }
    else if (strcmp(event, "sender_names") == 0)
    {
        struct json_object *names = NULL;

        if (json_object_object_get_ex(obj, "names", &names) &&
            json_object_is_type(names, json_type_array))
        {
            size_t i, size = json_object_array_length(names);
            for (i = 0; i < size; i++)
            {
                struct json_object *entry = json_object_array_get_idx(names, i);
                const char *jid = wassup_jstr(entry, "jid");
                const char *name = wassup_jstr(entry, "name");

                if (jid && name)
                    wassup_chat_rename_sender(jid, name);
            }
        }
    }
    else if (strcmp(event, "message_changed") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        const char *kind = wassup_jstr(obj, "kind");
        struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);

        if (chat)
        {
            chat->history_loaded = 0;
            chat->history_pending = 0;
            if (chat->buffer && weechat_current_buffer() == chat->buffer)
            {
                weechat_buffer_clear(chat->buffer);
                wassup_chat_request_history(chat, 0);
            }
            if (kind)
            {
                const char *word = "edited";
                int on = wassup_jbool(obj, "on");

                if (strcmp(kind, "delete") == 0)
                    word = "deleted";
                else if (strcmp(kind, "star") == 0)
                    word = on ? "starred" : "unstarred";
                else if (strcmp(kind, "keep") == 0)
                    word = on ? "kept" : "unkept";
                wassup_printf("%smessage %s in %s", weechat_prefix("network"),
                              word,
                              (chat->name && chat->name[0]) ? chat->name : chat->jid);
            }
        }
    }
    else if (strcmp(event, "typing") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        const char *state = wassup_jstr(obj, "state");
        const char *name = wassup_jstr(obj, "name");
        struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);

        if (chat && state)
        {
            if (strcmp(state, "composing") == 0)
                state = "typing";
            else if (strcmp(state, "paused") != 0)
                state = "off";
            wassup_chat_set_typing(chat, name, state);
        }
    }
    else if (strcmp(event, "presence") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        int unavailable = wassup_jbool(obj, "unavailable");
        long long last_seen = wassup_jll(obj, "last_seen", 0);
        struct t_wassup_chat *chat = wassup_chat_search(wassup_account, jid);
        char text[64];

        if (chat)
        {
            chat->online = !unavailable;
            chat->last_seen = unavailable ? last_seen : 0;
            if (!unavailable)
            {
                snprintf(text, sizeof(text), "online");
            }
            else if (last_seen > 0)
            {
                time_t when = (time_t)last_seen;
                time_t now = time(NULL);
                struct tm tm_when, tm_now;

                localtime_r(&when, &tm_when);
                localtime_r(&now, &tm_now);
                if (tm_when.tm_year == tm_now.tm_year &&
                    tm_when.tm_yday == tm_now.tm_yday)
                    snprintf(text, sizeof(text), "last seen %02d:%02d",
                             tm_when.tm_hour, tm_when.tm_min);
                else
                    snprintf(text, sizeof(text), "last seen %04d-%02d-%02d",
                             tm_when.tm_year + 1900, tm_when.tm_mon + 1,
                             tm_when.tm_mday);
            }
            else
            {
                snprintf(text, sizeof(text), "offline");
            }
            wassup_chat_set_presence(chat, text);
            wassup_server_nicklist_refresh(wassup_account);
        }
    }
    else if (strcmp(event, "message_status") == 0)
    {
        const char *jid = wassup_jstr(obj, "chat");
        const char *id = wassup_jstr(obj, "id");
        int status = (int)wassup_jll(obj, "status", 0);
        struct t_wassup_chat *chat =
            wassup_chat_search(wassup_account, jid);

        wassup_chat_update_status(chat, id, status);
    }
    else if (strcmp(event, "chat_deleted") == 0)
    {
        wassup_chat_forget(wassup_account, wassup_jstr(obj, "chat"));
    }
    else if (strcmp(event, "chat_cleared") == 0)
    {
        struct t_wassup_chat *chat =
            wassup_chat_search(wassup_account, wassup_jstr(obj, "chat"));

        wassup_chat_clear(chat);
    }
    else if (strcmp(event, "messages_expired") == 0)
    {
        struct json_object *chats = NULL;

        if (json_object_object_get_ex(obj, "chats", &chats) &&
            json_object_is_type(chats, json_type_array))
        {
            size_t i, size = json_object_array_length(chats);

            for (i = 0; i < size; i++)
            {
                struct json_object *entry = json_object_array_get_idx(chats, i);
                const char *jid = (entry &&
                                   json_object_is_type(entry, json_type_string))
                                      ? json_object_get_string(entry)
                                      : NULL;

                if (jid)
                    wassup_chat_reload(wassup_chat_search(wassup_account, jid));
            }
        }
    }
    else if (strcmp(event, "upload_progress") == 0)
    {
        const char *state = wassup_jstr(obj, "state");
        const char *path = wassup_jstr(obj, "path");
        long long percent = wassup_jll(obj, "percent", 0);
        const char *base = path ? strrchr(path, '/') : NULL;

        wassup_printf("%supload %s (%lld%%)%s%s",
                      weechat_prefix("network"),
                      state ? state : "?", percent,
                      base ? " " : "", base ? base + 1 : "");
    }
    else if (strcmp(event, "error") == 0)
    {
        wassup_error("%s", wassup_jstr(obj, "message"));
    }
}

int
wassup_handle_line(const char *line)
{
    struct json_object *obj;
    const char *event;

    if (!line || !line[0])
        return -1;
    wassup_debug_line("recv", line);
    obj = json_tokener_parse(line);
    if (!obj)
    {
        wassup_error("invalid JSON from weewassupd");
        return -1;
    }
    if (!json_object_is_type(obj, json_type_object))
    {
        json_object_put(obj);
        return -1;
    }

    event = wassup_jstr(obj, "event");
    if (event)
    {
        wassup_handle_event(obj, event);
    }
    else
    {
        wassup_handle_response(obj);
    }
    json_object_put(obj);
    return 0;
}

static void
wassup_daemon_clear_pending(void)
{
    struct t_wassup_chat *chat;

    if (!wassup_account)
        return;
    wassup_set_string(&wassup_account->state, "disconnected");
    free(wassup_account->resync_jid);
    wassup_account->resync_jid = NULL;
    for (chat = wassup_account->chats; chat; chat = chat->next_chat)
    {
        chat->history_pending = 0;
        chat->resync_sent = 0;
    }
}

void
wassup_daemon_disconnect_notice(void)
{
    wassup_daemon_clear_pending();
    wassup_error("connection to weewassupd lost (daemon may have exited)");
}

static int
wassup_spawn_daemon(void)
{
    char path[1024];
    char home_daemon[1024];
    char sock[1024];
    char state[1024];
    char log[1200];
    const char *home;
    pid_t pid;
    int status = 0;

    wassup_expand_path(weechat_config_string(wassup_config.daemon_path),
                       path, sizeof(path));
    if (!path[0])
        snprintf(path, sizeof(path), "weewassupd");

    if (!strchr(path, '/'))
    {
        home = getenv("HOME");
        if (home && home[0])
        {
            snprintf(home_daemon, sizeof(home_daemon),
                     "%s/.local/bin/weewassupd", home);
            if (access(home_daemon, X_OK) == 0)
                snprintf(path, sizeof(path), "%s", home_daemon);
        }
    }

    wassup_resolve_socket(sock, sizeof(sock));
    wassup_resolve_state_dir(state, sizeof(state));
    snprintf(log, sizeof(log), "%s/weewassupd.log", state);

    pid = fork();
    if (pid < 0)
    {
        wassup_error("fork failed: %s", strerror(errno));
        return -1;
    }
    if (pid == 0)
    {
        pid_t grandchild;
        int devnull;
        char *argv[20];
        char presence_arg[48];
        char age_arg[48];
        char size_arg[48];
        int n = 0;

        setsid();
        grandchild = fork();
        if (grandchild < 0)
            _exit(1);
        if (grandchild > 0)
            _exit(0);

        devnull = open("/dev/null", O_RDWR);
        if (devnull >= 0)
        {
            dup2(devnull, STDIN_FILENO);
            dup2(devnull, STDOUT_FILENO);
            dup2(devnull, STDERR_FILENO);
            if (devnull > STDERR_FILENO)
                close(devnull);
        }

        argv[n++] = path;
        argv[n++] = "--socket";
        argv[n++] = sock;
        argv[n++] = "--state-dir";
        argv[n++] = state;
        argv[n++] = "--log";
        argv[n++] = log;
        if (weechat_config_boolean(wassup_config.look_debug))
            argv[n++] = "--debug";
        snprintf(presence_arg, sizeof(presence_arg),
                 "--presence-auto-subscribe=%d",
                 weechat_config_integer(
                     wassup_config.look_presence_auto_subscribe));
        argv[n++] = presence_arg;
        if (weechat_config_integer(wassup_config.look_media_max_age_days) > 0)
        {
            snprintf(age_arg, sizeof(age_arg), "--media-max-age-days=%d",
                     weechat_config_integer(
                         wassup_config.look_media_max_age_days));
            argv[n++] = age_arg;
        }
        if (weechat_config_integer(wassup_config.look_media_max_size_mib) > 0)
        {
            snprintf(size_arg, sizeof(size_arg), "--media-max-size-mib=%d",
                     weechat_config_integer(
                         wassup_config.look_media_max_size_mib));
            argv[n++] = size_arg;
        }
        argv[n] = NULL;

        if (strchr(path, '/'))
            execv(path, argv);
        else
            execvp(path, argv);
        _exit(127);
    }

    waitpid(pid, &status, 0);
    if (!WIFEXITED(status) || WEXITSTATUS(status) != 0)
    {
        wassup_error("failed to start weewassupd");
        return -1;
    }
    return 0;
}

static int
wassup_spawn_retry_cb(const void *pointer, void *data, int remaining_calls)
{
    char sock[1024];
    struct json_object *request;

    (void)pointer;
    (void)data;
    if (!wassup_account)
        return WEECHAT_RC_OK;

    wassup_resolve_socket(sock, sizeof(sock));
    if (wassup_ipc_connect(sock) == 0)
    {
        wassup_account->spawn_attempts = 0;
        if (wassup_account->spawn_timer)
        {
            weechat_unhook(wassup_account->spawn_timer);
            wassup_account->spawn_timer = NULL;
        }
        wassup_printf("%sconnected to weewassupd", weechat_prefix("network"));
        if (wassup_account->pending_login)
        {
            request = wassup_request_new(wassup_account, "login");
            if (request)
                wassup_request_send(wassup_account, request);
            wassup_account->pending_login = 0;
        }
        request = wassup_request_new(wassup_account, "chats");
        if (request)
            wassup_request_send(wassup_account, request);
        request = wassup_request_new(wassup_account, "sender_names");
        if (request)
            wassup_request_send(wassup_account, request);
        return WEECHAT_RC_OK;
    }

    wassup_account->spawn_attempts++;
    if (remaining_calls <= 1)
    {
        char path[1024];
        char state[1024];

        wassup_expand_path(weechat_config_string(wassup_config.daemon_path),
                           path, sizeof(path));
        wassup_resolve_state_dir(state, sizeof(state));
        wassup_error("weewassupd did not start (%s). Install it with "
                     "'make install' or set daemon.path; log: %s/weewassupd.log",
                     path[0] ? path : "weewassupd", state);
        if (wassup_account->spawn_timer)
        {
            weechat_unhook(wassup_account->spawn_timer);
            wassup_account->spawn_timer = NULL;
        }
    }
    return WEECHAT_RC_OK;
}

void
wassup_daemon_connect(int login)
{
    char sock[1024];
    struct json_object *request;

    if (!wassup_account)
        return;

    wassup_resolve_socket(sock, sizeof(sock));
    if (wassup_ipc_connect(sock) == 0)
    {
        wassup_chats_print_pending = 0;
        if (login)
        {
            request = wassup_request_new(wassup_account, "login");
            if (request)
                wassup_request_send(wassup_account, request);
        }
        request = wassup_request_new(wassup_account, "chats");
        if (request)
            wassup_request_send(wassup_account, request);
        request = wassup_request_new(wassup_account, "sender_names");
        if (request)
            wassup_request_send(wassup_account, request);
        return;
    }

    if (!weechat_config_boolean(wassup_config.daemon_auto_start))
    {
        wassup_error("weewassupd is not running (%s); start it or enable "
                     "daemon.auto_start", sock);
        return;
    }
    if (wassup_account->spawn_timer)
        return;

    wassup_printf("%sstarting weewassupd...", weechat_prefix("network"));
    if (wassup_spawn_daemon() != 0)
        return;
    wassup_account->pending_login = login;
    wassup_account->spawn_attempts = 0;
    wassup_account->spawn_timer = weechat_hook_timer(
        200, 0, 30, &wassup_spawn_retry_cb, NULL, NULL);
}

static int
wassup_autoconnect_cb(const void *pointer, void *data, int remaining_calls)
{
    const char *wc_auto;

    (void)pointer;
    (void)data;
    (void)remaining_calls;

    if (!weechat_config_boolean(wassup_config.daemon_auto_connect))
        return WEECHAT_RC_OK;
    wc_auto = weechat_info_get("auto_connect", "");
    if (wc_auto && strcmp(wc_auto, "0") == 0)
        return WEECHAT_RC_OK;
    wassup_daemon_connect(1);
    return WEECHAT_RC_OK;
}

static struct t_wassup_chat *
wassup_command_chat(struct t_gui_buffer *buffer)
{
    struct t_wassup_chat *chat = wassup_chat_from_buffer(buffer);

    if (!chat)
        chat = wassup_chat_from_buffer(weechat_current_buffer());
    return chat;
}

static int
wassup_open_file_cb(const void *pointer, void *data, const char *signal,
                    struct t_hashtable *hashtable)
{
    const char *tags;
    const char *full_name;
    struct t_gui_buffer *buffer;

    (void)pointer;
    (void)data;
    (void)signal;

    if (!hashtable)
        return WEECHAT_RC_OK;
    if (wassup_unloading)
        return WEECHAT_RC_OK;
    tags = weechat_hashtable_get(hashtable, "_chat_line_tags");
    full_name = weechat_hashtable_get(hashtable, "_buffer_full_name");
    buffer = (full_name && full_name[0])
                 ? weechat_buffer_search("==", full_name)
                 : weechat_current_buffer();
    if (buffer && wassup_is_chat_buffer(buffer))
        wassup_open_file_from_tags(buffer, tags);
    return WEECHAT_RC_OK;
}

struct t_wassup_cmd_ctx
{
    struct t_gui_buffer *buffer;
    int argc;
    char **argv;
    char **argv_eol;
};

typedef int (*wassup_cmd_fn)(const struct t_wassup_cmd_ctx *ctx);

static int cmd_connect(const struct t_wassup_cmd_ctx *ctx);
static int cmd_reconnect(const struct t_wassup_cmd_ctx *ctx);
static int cmd_disconnect(const struct t_wassup_cmd_ctx *ctx);
static int cmd_logout(const struct t_wassup_cmd_ctx *ctx);
static int cmd_pair(const struct t_wassup_cmd_ctx *ctx);
static int cmd_status(const struct t_wassup_cmd_ctx *ctx);
static int cmd_chats(const struct t_wassup_cmd_ctx *ctx);
static int cmd_names(const struct t_wassup_cmd_ctx *ctx);
static int cmd_contacts(const struct t_wassup_cmd_ctx *ctx);
static int cmd_syncstate(const struct t_wassup_cmd_ctx *ctx);
static int cmd_open(const struct t_wassup_cmd_ctx *ctx);
static int cmd_history(const struct t_wassup_cmd_ctx *ctx);
static int cmd_more(const struct t_wassup_cmd_ctx *ctx);
static int cmd_search(const struct t_wassup_cmd_ctx *ctx);
static int cmd_resync(const struct t_wassup_cmd_ctx *ctx);
static int cmd_reparse(const struct t_wassup_cmd_ctx *ctx);
static int cmd_create(const struct t_wassup_cmd_ctx *ctx);
static int cmd_join(const struct t_wassup_cmd_ctx *ctx);
static int cmd_invite(const struct t_wassup_cmd_ctx *ctx);
static int cmd_group_members(const struct t_wassup_cmd_ctx *ctx);
static int cmd_members(const struct t_wassup_cmd_ctx *ctx);
static int cmd_leave(const struct t_wassup_cmd_ctx *ctx);
static int cmd_expire(const struct t_wassup_cmd_ctx *ctx);
static int cmd_mute(const struct t_wassup_cmd_ctx *ctx);
static int cmd_archive(const struct t_wassup_cmd_ctx *ctx);
static int cmd_forget(const struct t_wassup_cmd_ctx *ctx);
static int cmd_clear(const struct t_wassup_cmd_ctx *ctx);
static int cmd_send(const struct t_wassup_cmd_ctx *ctx);
static int cmd_reply(const struct t_wassup_cmd_ctx *ctx);
static int cmd_edit(const struct t_wassup_cmd_ctx *ctx);
static int cmd_forward(const struct t_wassup_cmd_ctx *ctx);
static int cmd_download(const struct t_wassup_cmd_ctx *ctx);
static int cmd_pin(const struct t_wassup_cmd_ctx *ctx);
static int cmd_info(const struct t_wassup_cmd_ctx *ctx);
static int cmd_export(const struct t_wassup_cmd_ctx *ctx);
static int cmd_delete(const struct t_wassup_cmd_ctx *ctx);
static int cmd_react(const struct t_wassup_cmd_ctx *ctx);
static int cmd_upload(const struct t_wassup_cmd_ctx *ctx);
static int cmd_read(const struct t_wassup_cmd_ctx *ctx);
static int cmd_quit(const struct t_wassup_cmd_ctx *ctx);
static int cmd_debug(const struct t_wassup_cmd_ctx *ctx);
static int cmd_version(const struct t_wassup_cmd_ctx *ctx);
static int cmd_help(const struct t_wassup_cmd_ctx *ctx);
static int cmd_follow(const struct t_wassup_cmd_ctx *ctx);
static int cmd_poll(const struct t_wassup_cmd_ctx *ctx);
static int cmd_vote(const struct t_wassup_cmd_ctx *ctx);
static int cmd_star(const struct t_wassup_cmd_ctx *ctx);
static int cmd_keep(const struct t_wassup_cmd_ctx *ctx);
static int cmd_flagged(const struct t_wassup_cmd_ctx *ctx);
static int cmd_pinchat(const struct t_wassup_cmd_ctx *ctx);
static int cmd_groupset(const struct t_wassup_cmd_ctx *ctx);
static int cmd_location(const struct t_wassup_cmd_ctx *ctx);
static int cmd_contact(const struct t_wassup_cmd_ctx *ctx);
static int cmd_sticker(const struct t_wassup_cmd_ctx *ctx);
static int cmd_uploadcancel(const struct t_wassup_cmd_ctx *ctx);

/* One row per /cwassup subcommand: dispatch, Tab completion, /help args and
 * the help listing are all generated from this table. */
struct t_wassup_command
{
    const char *name;
    const char *usage;      /* arguments as shown in /help, NULL for none */
    const char *completion; /* argument completion template, NULL for none */
    const char *help;
    wassup_cmd_fn handler;
};

static const struct t_wassup_command wassup_commands[] = {
    {"connect", NULL, NULL, "Start weewassupd / connect to WhatsApp", cmd_connect},
    {"reconnect", NULL, NULL, "Reconnect the WhatsApp websocket", cmd_reconnect},
    {"disconnect", NULL, NULL, "Drop the WhatsApp websocket (session kept)", cmd_disconnect},
    {"logout", "-yes", "-yes", "Unlink this device and delete the local session", cmd_logout},
    {"pair", "<phone>", NULL, "Pair with a phone number (digits, international)", cmd_pair},
    {"status", NULL, NULL, "Show connection and local history status", cmd_status},
    {"chats", NULL, NULL, "List known chats", cmd_chats},
    {"names", NULL, NULL, "Refresh DM names from contacts", cmd_names},
    {"contacts", NULL, NULL, "Pick a contact to start a chat", cmd_contacts},
    {"syncstate", NULL, NULL, "Re-sync deleted/muted/archived chat state", cmd_syncstate},
    {"open", "[name|jid|phone]", "%(wassup_chats)", "Open a chat (picker when ambiguous or empty)", cmd_open},
    {"history", "[count]", NULL, "Load local history into the current chat", cmd_history},
    {"more", "[count]", NULL, "Load older local history into the current chat", cmd_more},
    {"search", "[-all] <text>", "-all", "Search local history (current chat or all)", cmd_search},
    {"resync", "[count]", NULL, "Re-fetch recent history from the phone", cmd_resync},
    {"reparse", "[-all] [count]", "-all", "Re-parse stored raw messages locally", cmd_reparse},
    {"create", "[\"<name>\" <phone|jid> [more...]]", NULL, "Create a group, or open a guided form", cmd_create},
    {"join", "<link>", NULL, "Join a group from a chat.whatsapp.com link", cmd_join},
    {"invite", "[-reset]", "-reset", "Show the group invite link, or reset it", cmd_invite},
    {"follow", "<link|code|jid>", NULL, "Follow a WhatsApp channel/newsletter", cmd_follow},
    {"unfollow", "[<link|code|jid>]", NULL, "Unfollow the current or named channel", cmd_follow},
    {"add", "[<phone|jid> ...]", "%(wassup_participants)", "Add members, or pick from contacts", cmd_group_members},
    {"remove", "<phone|jid> [more...]", "%(wassup_participants)", "Remove members from the current group", cmd_group_members},
    {"promote", "<phone|jid> [more...]", "%(wassup_participants)", "Make members group admins", cmd_group_members},
    {"demote", "<phone|jid> [more...]", "%(wassup_participants)", "Remove admin rights from members", cmd_group_members},
    {"members", NULL, NULL, "Pick a group member to promote, demote or remove", cmd_members},
    {"leave", "-yes", "-yes", "Leave the current group", cmd_leave},
    {"expire", "<off|24h|7d|90d>", "off|24h|7d|90d", "Set disappearing messages", cmd_expire},
    {"mute", "[8h|1d|1w|forever]", "8h|1d|1w|forever", "Mute the current chat", cmd_mute},
    {"unmute", NULL, NULL, "Unmute the current chat", cmd_mute},
    {"archive", NULL, NULL, "Archive the current chat", cmd_archive},
    {"unarchive", NULL, NULL, "Unarchive the current chat", cmd_archive},
    {"forget", "[<name|jid>] -yes", "%(wassup_chats)|-yes", "Remove local history (phone unchanged)", cmd_forget},
    {"clear", "-yes", "-yes", "Clear local messages but keep the chat", cmd_clear},
    {"send", "<text>", NULL, "Send text to the current chat", cmd_send},
    {"reply", "[<text>|-cancel]", NULL, "Reply to the latest incoming message, or pick a target", cmd_reply},
    {"edit", "[-cancel]", NULL, "Pick one of your messages and edit its text", cmd_edit},
    {"forward", NULL, NULL, "Pick a message and a destination chat", cmd_forward},
    {"download", NULL, NULL, "Pick stored media and download it", cmd_download},
    {"pin", NULL, NULL, "Pin a message for everyone", cmd_pin},
    {"unpin", NULL, NULL, "Unpin a message for everyone", cmd_pin},
    {"info", NULL, NULL, "Show chat type, flags and group details", cmd_info},
    {"export", "[txt|json|html]", NULL, "Write the current chat to a local text file", cmd_export},
    {"delete", NULL, NULL, "Pick one of your messages and revoke it", cmd_delete},
    {"react", "[emoji] [id]", "%(wassup_emojis)", "React to a message (picker without emoji)", cmd_react},
    {"unreact", "[id]", NULL, "Remove your reaction", cmd_react},
    {"upload", "<file> [caption]", "%(filename)", "Send a file to the current chat", cmd_upload},
    {"read", NULL, NULL, "Mark the current chat read", cmd_read},
    {"quit", NULL, NULL, "Stop weewassupd", cmd_quit},
    {"debug", NULL, NULL, "Toggle raw JSON logging", cmd_debug},
    {"version", NULL, NULL, "Show plugin and daemon versions", cmd_version},
    {"poll", "[question] [options] [max]", NULL, "Create a poll, or open a guided form", cmd_poll},
    {"vote", "[<poll-id>] <option>...", NULL, "Vote in a poll, or pick a poll", cmd_vote},
    {"star", "[<id>]", NULL, "Star a message (picker without id)", cmd_star},
    {"unstar", "[<id>]", NULL, "Unstar a message (picker without id)", cmd_star},
    {"starred", NULL, NULL, "List starred messages in this chat", cmd_flagged},
    {"keep", "[<id>]", NULL, "Keep a message in a disappearing chat", cmd_keep},
    {"unkeep", "[<id>]", NULL, "Unkeep a message", cmd_keep},
    {"kept", NULL, NULL, "List kept messages in this chat", cmd_flagged},
    {"pinchat", NULL, NULL, "Pin this chat to the top of chat lists", cmd_pinchat},
    {"unpinchat", NULL, NULL, "Unpin this chat", cmd_pinchat},
    {"groupset", "[<field> <value>]", NULL, "Show/change group settings, or open a form", cmd_groupset},
    {"location", "<lat> <lng> [name]", NULL, "Send a location pin", cmd_location},
    {"contact", "<phone> [name]", NULL, "Send a contact card", cmd_contact},
    {"sticker", "<file.webp>", "%(filename)", "Send a WebP sticker file", cmd_sticker},
    {"upload-cancel", NULL, NULL, "Cancel the current upload", cmd_uploadcancel},
    {"help", NULL, NULL, "Show this help", cmd_help},
};

static void
wassup_cmd_help(void)
{
    size_t i;

    wassup_printf("%s/cwassup <command>%s", weechat_color("bold"),
                  weechat_color("reset"));
    for (i = 0; i < sizeof(wassup_commands) / sizeof(wassup_commands[0]); i++)
    {
        const struct t_wassup_command *c = &wassup_commands[i];
        char usage[128];

        if (c->usage && c->usage[0])
            snprintf(usage, sizeof(usage), "%s %s", c->name, c->usage);
        else
            snprintf(usage, sizeof(usage), "%s", c->name);
        wassup_printf("  %-28s %s", usage, c->help);
    }
}

static struct t_wassup_chat *
wassup_find_chat(const char *needle)
{
    struct t_wassup_chat *chat;
    char digits[64];
    size_t n = 0;
    const char *p;

    if (!needle || !needle[0])
        return NULL;
    for (chat = wassup_account->chats; chat; chat = chat->next_chat)
    {
        if (chat->jid && weechat_strcasecmp(chat->jid, needle) == 0)
            return chat;
        if (chat->name && weechat_strcasecmp(chat->name, needle) == 0)
            return chat;
    }
    for (chat = wassup_account->chats; chat; chat = chat->next_chat)
    {
        if (chat->name && weechat_strcasestr(chat->name, needle))
            return chat;
    }

    if (strchr(needle, '@'))
    {
        if (strstr(needle, "@g.us"))
            return wassup_chat_ensure(wassup_account, needle, needle, "group", 0);
        return wassup_chat_ensure(wassup_account, needle, needle, "dm", 0);
    }

    for (p = needle; *p && n + 1 < sizeof(digits); p++)
    {
        if (*p >= '0' && *p <= '9')
            digits[n++] = *p;
    }
    digits[n] = '\0';
    if (n >= 6)
    {
        char jid[128];
        snprintf(jid, sizeof(jid), "%s@s.whatsapp.net", digits);
        return wassup_chat_ensure(wassup_account, jid, digits, "dm", 0);
    }
    return NULL;
}

static void
wassup_cmd_open(const char *needle)
{
    struct t_wassup_chat *chat = wassup_find_chat(needle);
    const char *full_name;
    char command[512];

    if (!chat)
    {
        wassup_error("no chat matching '%s'", needle ? needle : "");
        return;
    }
    if (!chat->buffer)
    {
        /* ensure() already tried; create a live buffer for this chat */
        wassup_chat_ensure(wassup_account, chat->jid, chat->name, chat->kind, 1);
    }
    if (!chat->buffer)
    {
        wassup_error("could not create buffer for %s", chat->jid);
        return;
    }
    full_name = weechat_buffer_get_string(chat->buffer, "full_name");
    weechat_buffer_set(chat->buffer, "hidden", "0");
    snprintf(command, sizeof(command), "/buffer %s",
             (full_name && full_name[0]) ? full_name : "");
    weechat_command(chat->buffer, command);
}

static void
wassup_request_participants(struct json_object *request, int argc, char **argv,
                            int start)
{
    struct json_object *list;
    int i;

    if (!request || start >= argc)
        return;
    list = json_object_new_array();
    if (!list)
        return;
    for (i = start; i < argc; i++)
        json_object_array_add(list, json_object_new_string(argv[i]));
    json_object_object_add(request, "participants", list);
}

static struct wassup_picker_entry *
wassup_chat_entries(const char *needle, size_t *out_count)
{
    struct t_wassup_chat *chat;
    struct wassup_picker_entry *entries;
    size_t capacity = 0, count = 0;

    *out_count = 0;
    for (chat = wassup_account->chats; chat; chat = chat->next_chat)
        capacity++;
    if (capacity == 0)
        return NULL;
    entries = calloc(capacity, sizeof(*entries));
    if (!entries)
        return NULL;
    for (chat = wassup_account->chats; chat; chat = chat->next_chat)
    {
        struct wassup_picker_entry *entry;
        const char *kind;
        const char *name;

        if (needle && needle[0] &&
            !((chat->name && weechat_strcasestr(chat->name, needle)) ||
              (chat->jid && weechat_strcasestr(chat->jid, needle))))
            continue;
        entry = &entries[count++];
        name = (chat->name && chat->name[0]) ? chat->name : chat->jid;
        kind = (chat->kind && chat->kind[0]) ? chat->kind : "dm";
        snprintf(entry->label, sizeof(entry->label), "%s", name);
        snprintf(entry->sublabel, sizeof(entry->sublabel), "%s  %s",
                 strcmp(kind, "channel") == 0 ? "channel"
                                              : (strcmp(kind, "group") == 0
                                                     ? "group" : "dm"),
                 chat->jid);
        snprintf(entry->value, sizeof(entry->value), "%s", chat->jid);
        entry->selectable = 1;
        wassup_sanitize_text(entry->label);
        wassup_sanitize_text(entry->sublabel);
        wassup_utf8_trim(entry->label);
        wassup_utf8_trim(entry->sublabel);
    }
    *out_count = count;
    return entries;
}

static void
wassup_open_select_cb(const struct wassup_picker_entry *entry, void *data)
{
    (void)data;
    if (entry && entry->value[0])
        wassup_cmd_open(entry->value);
}

static void
wassup_cmd_open_pick(const char *needle)
{
    struct t_wassup_chat *chat;
    struct t_wassup_chat *exact = NULL;
    struct wassup_picker_entry *entries;
    size_t count = 0;
    size_t digits = 0;
    const char *p;

    if (needle && needle[0])
    {
        for (chat = wassup_account->chats; chat; chat = chat->next_chat)
        {
            if ((chat->jid && weechat_strcasecmp(chat->jid, needle) == 0) ||
                (chat->name && weechat_strcasecmp(chat->name, needle) == 0))
            {
                exact = chat;
                break;
            }
        }
        if (exact)
        {
            wassup_cmd_open(exact->jid);
            return;
        }
        for (p = needle; *p; p++)
        {
            if (*p >= '0' && *p <= '9')
                digits++;
        }
        if (strchr(needle, '@') || digits >= 6)
        {
            chat = wassup_find_chat(needle);
            if (chat)
            {
                wassup_cmd_open(chat->jid);
                return;
            }
        }
    }

    entries = wassup_chat_entries(needle, &count);
    if (count == 0)
    {
        wassup_error("no chats known yet");
    }
    else if (!entries)
    {
        wassup_error("out of memory building chat picker");
    }
    else if (count == 1)
    {
        wassup_cmd_open(entries[0].value);
    }
    else if (!wassup_picker_open("open", "Open a chat", entries, count,
                                 &wassup_open_select_cb, NULL, NULL))
    {
        wassup_error("could not open the chat picker");
    }
    free(entries);
}

static int
wassup_create_form_submit(const struct wassup_form_field *fields, size_t count,
                          void *data, char *error, size_t error_size)
{
    struct json_object *request;
    struct json_object *participants;
    char raw[512];
    char *save = NULL;
    char *token;

    (void)data;
    if (count < 2 || !fields[0].value[0])
    {
        snprintf(error, error_size, "group name is required");
        return -1;
    }
    request = wassup_request_new(wassup_account, "create");
    if (!request)
    {
        snprintf(error, error_size, "cannot build request");
        return -1;
    }
    json_object_object_add(request, "text",
                           json_object_new_string(fields[0].value));
    participants = json_object_new_array();
    if (!participants)
    {
        json_object_put(request);
        snprintf(error, error_size, "out of memory");
        return -1;
    }
    snprintf(raw, sizeof(raw), "%s", fields[1].value);
    for (token = strtok_r(raw, ",;", &save); token;
         token = strtok_r(NULL, ",;", &save))
    {
        char *start = token;
        char *end;

        while (*start == ' ' || *start == '\t')
            start++;
        end = start + strlen(start);
        while (end > start && (end[-1] == ' ' || end[-1] == '\t'))
            *--end = '\0';
        if (*start)
            json_object_array_add(participants,
                                  json_object_new_string(start));
    }
    if (json_object_array_length(participants) == 0)
    {
        json_object_put(participants);
        json_object_put(request);
        snprintf(error, error_size, "enter at least one participant");
        return -1;
    }
    json_object_object_add(request, "participants", participants);
    if (wassup_request_send(wassup_account, request) != 0)
    {
        snprintf(error, error_size, "failed to send request");
        return -1;
    }
    return 0;
}

static void
wassup_open_create_form(const char *name)
{
    struct wassup_form_field fields[2];

    memset(fields, 0, sizeof(fields));
    snprintf(fields[0].label, sizeof(fields[0].label), "Group name");
    if (name && name[0])
        snprintf(fields[0].value, sizeof(fields[0].value), "%s", name);
    snprintf(fields[1].label, sizeof(fields[1].label),
             "Participants (comma-separated phone/JID)");
    if (!wassup_form_open("create", "Create a WhatsApp group", fields, 2,
                          &wassup_create_form_submit, NULL, NULL))
        wassup_error("could not open the create-group form");
}

static int
cmd_connect(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)cmd;
    (void)chat;
    (void)request;
    wassup_daemon_connect(1);
    return WEECHAT_RC_OK;
}
static int
cmd_reconnect(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)argc;
    (void)argv_eol;
    (void)cmd;
    (void)chat;
        if (!wassup_ipc_is_connected())
        {
            wassup_daemon_connect(1);
            return WEECHAT_RC_OK;
        }
        request = wassup_request_new(wassup_account, "reconnect");
        if (request)
            wassup_request_send(wassup_account, request);
    return WEECHAT_RC_OK;
}

static int
cmd_disconnect(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)argc;
    (void)argv_eol;
    (void)cmd;
    (void)chat;
        request = wassup_request_new(wassup_account, "disconnect");
        if (request)
            wassup_request_send(wassup_account, request);
    return WEECHAT_RC_OK;
}

static int
cmd_logout(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)argc;
    (void)argv_eol;
    (void)cmd;
    (void)chat;
        if (argc < 3 || weechat_strcasecmp(argv[2], "-yes") != 0)
        {
            wassup_error("this unlinks the device; use /cwassup logout -yes");
            return WEECHAT_RC_OK;
        }
        request = wassup_request_new(wassup_account, "logout");
        if (request)
            wassup_request_send(wassup_account, request);
    return WEECHAT_RC_OK;
}

static int
cmd_pair(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)chat;
        if (argc < 3)
        {
            wassup_error("usage: /cwassup pair <international phone, digits only>");
            return WEECHAT_RC_OK;
        }
        if (!wassup_ipc_is_connected())
        {
            wassup_daemon_connect(0);
            wassup_error("daemon starting; run /cwassup pair again in a moment");
            return WEECHAT_RC_OK;
        }
        request = wassup_request_new(wassup_account, "pair");
        if (request)
        {
            json_object_object_add(request, "phone",
                                   json_object_new_string(argv_eol[2]));
            wassup_request_send(wassup_account, request);
        }
    return WEECHAT_RC_OK;
}

static int
cmd_status(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)chat;
        if (wassup_ipc_is_connected())
        {
            request = wassup_request_new(wassup_account, "status");
            if (request)
                wassup_request_send(wassup_account, request);
        }
        else
        {
            wassup_printf("%sdaemon not connected; state=%s", weechat_prefix("network"),
                          wassup_account->state ? wassup_account->state : "idle");
        }
    return WEECHAT_RC_OK;
}

static int
cmd_chats(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)chat;
        wassup_chats_print_pending = 1;
        request = wassup_request_new(wassup_account, "chats");
        if (request && wassup_request_send(wassup_account, request) != 0)
            wassup_chats_print_pending = 0;
    return WEECHAT_RC_OK;
}

static int
cmd_names(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)chat;
        request = wassup_request_new(wassup_account, "names");
        if (request)
            wassup_request_send(wassup_account, request);
    return WEECHAT_RC_OK;
}

static int
cmd_open(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)argv;
    (void)chat;
    (void)request;
        char *needle = (argc >= 3) ? strdup(argv_eol[2]) : NULL;

        wassup_trim_whitespace(needle);
        wassup_cmd_open_pick(needle);
        free(needle);
    return WEECHAT_RC_OK;
}

static int
cmd_search(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
        int all = (argc >= 3 &&
                   weechat_strcasecmp(argv[2], "-all") == 0);
        int start = all ? 3 : 2;

        if (argc <= start)
        {
            wassup_error("usage: /cwassup search [-all] <text>");
        }
        else
        {
            chat = all ? NULL : wassup_command_chat(buffer);
            request = wassup_request_new(wassup_account, "search");
            if (request)
            {
                json_object_object_add(request, "text",
                                       json_object_new_string(argv_eol[start]));
                if (chat)
                    json_object_object_add(request, "chat",
                                           json_object_new_string(chat->jid));
                json_object_object_add(request, "limit",
                                       json_object_new_int(50));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_syncstate(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)chat;
        request = wassup_request_new(wassup_account, "syncstate");
        if (request)
        {
            wassup_request_send(wassup_account, request);
            wassup_printf("%srequesting a full chat app-state sync...",
                          weechat_prefix("network"));
        }
    return WEECHAT_RC_OK;
}

static int
cmd_history(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
    (void)request;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
            return WEECHAT_RC_OK;
        }
        wassup_chat_reload_limit(chat, (argc >= 3) ? atoi(argv[2]) : 0);
    return WEECHAT_RC_OK;
}

static int
cmd_more(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
    (void)request;
        int count = (argc >= 3) ? atoi(argv[2]) : 100;
        int base, total;

        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
            return WEECHAT_RC_OK;
        }
        if (count <= 0)
            count = 100;
        if (count > 500)
            count = 500;
        base = chat->history_limit > 0
                   ? chat->history_limit
                   : weechat_config_integer(wassup_config.look_history_count);
        if (base <= 0)
            base = 100;
        total = base + count;
        if (total > 1000)
            total = 1000;
        if (total <= base)
        {
            wassup_error("already at the 1000-message history limit");
            return WEECHAT_RC_OK;
        }
        wassup_chat_reload_limit(chat, total);
        wassup_printf("%sloading up to %d messages from local history",
                      weechat_prefix("network"), total);
    return WEECHAT_RC_OK;
}

static int
cmd_resync(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv;
    (void)argv_eol;
    (void)request;
        int count;

        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
            return WEECHAT_RC_OK;
        }
        if (!wassup_ipc_is_connected())
        {
            wassup_error("not connected to weewassupd (run /cwassup connect)");
            return WEECHAT_RC_OK;
        }
        if (wassup_account->resync_jid)
        {
            wassup_error("history resync already in progress");
            return WEECHAT_RC_OK;
        }
        count = (argc >= 3) ? atoi(argv[2]) : 50;
        if (count <= 0 || count > 200)
            count = 50;

        if (wassup_chat_resync(chat, count) == 0)
            wassup_printf("%srequesting history from the phone...",
                          weechat_prefix("network"));
    return WEECHAT_RC_OK;
}

static int
cmd_reparse(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
        int count = (argc >= 3 && weechat_strcasecmp(argv[2], "-all") != 0)
                        ? atoi(argv[2]) : 200;
        int all = (argc >= 3 && weechat_strcasecmp(argv[2], "-all") == 0);

        if (count <= 0 || count > 1000)
            count = 200;
        chat = all ? NULL : wassup_command_chat(buffer);
        if (!all && !chat)
        {
            wassup_error("run this in a WhatsApp chat buffer, or use "
                         "/cwassup reparse -all");
            return WEECHAT_RC_OK;
        }
        request = wassup_request_new(wassup_account, "reparse");
        if (request)
        {
            if (chat)
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
            json_object_object_add(request, "limit",
                                   json_object_new_int(count));
            wassup_request_send(wassup_account, request);
        }
    return WEECHAT_RC_OK;
}

static int
cmd_create(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)chat;
        if (argc < 4)
        {
            wassup_open_create_form(argc >= 3 ? argv_eol[2] : NULL);
        }
        else
        {
            request = wassup_request_new(wassup_account, "create");
            if (request)
            {
                json_object_object_add(request, "text",
                                       json_object_new_string(argv[2]));
                wassup_request_participants(request, argc, argv, 3);
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_join(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)argv;
    (void)chat;
        if (argc < 3)
        {
            wassup_error("usage: /cwassup join <chat.whatsapp.com link>");
        }
        else
        {
            request = wassup_request_new(wassup_account, "join");
            if (request)
            {
                json_object_object_add(request, "text",
                                       json_object_new_string(argv_eol[2]));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_group_members(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)argv_eol;
        const char *action = NULL;

        if (weechat_strcasecmp(cmd, "add") == 0)
            action = "add";
        else if (weechat_strcasecmp(cmd, "remove") == 0)
            action = "remove";
        else if (weechat_strcasecmp(cmd, "promote") == 0)
            action = "promote";
        else
            action = "demote";

        chat = wassup_command_chat(buffer);
        if (!chat || !chat->kind || strcmp(chat->kind, "group") != 0)
        {
            wassup_error("run this in a group buffer");
        }
        else if (argc < 3 && strcmp(action, "add") == 0)
        {
            wassup_contacts_add_mode = 1;
            snprintf(wassup_add_chat, sizeof(wassup_add_chat), "%s",
                     chat->jid);
            request = wassup_request_new(wassup_account, "contacts");
            if (request)
                wassup_request_send(wassup_account, request);
        }
        else if (argc < 3)
        {
            wassup_error("usage: /cwassup %s <phone|jid> [more...]", action);
        }
        else
        {
            request = wassup_request_new(wassup_account, action);
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                wassup_request_participants(request, argc, argv, 2);
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_invite(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat || !chat->kind || strcmp(chat->kind, "group") != 0)
        {
            wassup_error("run this in a group buffer");
        }
        else if (argc >= 3 && weechat_strcasecmp(argv[2], "-reset") != 0)
        {
            wassup_error("usage: /cwassup invite [-reset]");
        }
        else
        {
            request = wassup_request_new(wassup_account, "invite");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                if (argc >= 3)
                    json_object_object_add(request, "text",
                                           json_object_new_string("reset"));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_members(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat || !chat->kind || strcmp(chat->kind, "group") != 0)
        {
            wassup_error("run this in a group buffer");
        }
        else
        {
            request = wassup_request_new(wassup_account, "members");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_leave(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat || !chat->kind || strcmp(chat->kind, "group") != 0)
        {
            wassup_error("run this in a group buffer");
        }
        else if (argc < 3 || weechat_strcasecmp(argv[2], "-yes") != 0)
        {
            wassup_error("usage: /cwassup leave -yes");
        }
        else
        {
            request = wassup_request_new(wassup_account, "leave");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_mute(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)argv_eol;
        int mute = weechat_strcasecmp(cmd, "mute") == 0;

        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else
        {
            request = wassup_request_new(wassup_account,
                                         mute ? "mute" : "unmute");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                if (mute && argc >= 3)
                    json_object_object_add(request, "text",
                                           json_object_new_string(argv[2]));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_archive(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)argc;
    (void)argv;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else
        {
            request = wassup_request_new(
                wassup_account,
                weechat_strcasecmp(cmd, "archive") == 0 ? "archive"
                                                        : "unarchive");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_expire(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else if (chat->kind && strcmp(chat->kind, "channel") == 0)
        {
            wassup_error("WhatsApp channels are read-only");
        }
        else if (argc < 3)
        {
            wassup_error("usage: /cwassup expire "
                         "<off|24h|7d|90d>");
        }
        else
        {
            request = wassup_request_new(wassup_account, "expire");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                json_object_object_add(request, "text",
                                       json_object_new_string(argv[2]));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_clear(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else if (argc < 3 || weechat_strcasecmp(argv[2], "-yes") != 0)
        {
            wassup_error("usage: /cwassup clear -yes");
        }
        else
        {
            request = wassup_request_new(wassup_account, "clear");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_forget(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
        char needle[256] = "";
        char jid[256] = "";
        size_t used = 0;
        int i;

        if (argc < 3 || weechat_strcasecmp(argv[argc - 1], "-yes") != 0)
        {
            wassup_error("usage: /cwassup forget -yes or "
                         "/cwassup forget <name|jid> -yes");
        }
        else if (argc == 3)
        {
            chat = wassup_command_chat(buffer);
            if (!chat)
            {
                wassup_error("run this in a WhatsApp chat buffer, or name "
                             "the chat: /cwassup forget <name|jid> -yes");
            }
            else
            {
                snprintf(jid, sizeof(jid), "%s", chat->jid);
            }
        }
        else
        {
            for (i = 2; i < argc - 1 && used + 1 < sizeof(needle); i++)
            {
                int written = snprintf(needle + used, sizeof(needle) - used,
                                       "%s%s", i > 2 ? " " : "", argv[i]);
                if (written < 0)
                    break;
                used += (size_t)written;
            }
            needle[sizeof(needle) - 1] = '\0';
            chat = wassup_find_chat(needle);
            if (!chat)
            {
                wassup_error("no chat matching '%s'", needle);
            }
            else
            {
                snprintf(jid, sizeof(jid), "%s", chat->jid);
            }
        }
        if (jid[0])
        {
            request = wassup_request_new(wassup_account, "forget");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(jid));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_reply(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else if (chat->kind && strcmp(chat->kind, "channel") == 0)
        {
            wassup_error("WhatsApp channels are read-only");
        }
        else if (argc >= 3 &&
                 weechat_strcasecmp(argv[2], "-cancel") == 0)
        {
            wassup_chat_clear_reply_target(chat);
            wassup_printf("%sreply cancelled", weechat_prefix("network"));
        }
        else if (argc < 3)
        {
            request = wassup_request_new(wassup_account, "replytargets");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                json_object_object_add(request, "limit",
                                       json_object_new_int(20));
                wassup_request_send(wassup_account, request);
            }
        }
        else if (!chat->last_in_id || !chat->last_in_id[0])
        {
            wassup_error("no incoming message to reply to");
        }
        else
        {
            char *expanded;

            wassup_chat_clear_reply_target(chat);
            wassup_chat_clear_edit_target(chat);
            expanded = wassup_emoji_replace(argv_eol[2]);
            request = wassup_request_new(wassup_account, "reply");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                json_object_object_add(
                    request, "text",
                    json_object_new_string(expanded ? expanded : argv_eol[2]));
                json_object_object_add(request, "message_id",
                                       json_object_new_string(chat->last_in_id));
                if (chat->last_in_sender && chat->last_in_sender[0])
                    json_object_object_add(
                        request, "sender",
                        json_object_new_string(chat->last_in_sender));
                wassup_request_send(wassup_account, request);
            }
            free(expanded);
        }
    return WEECHAT_RC_OK;
}

static int
cmd_edit(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else if (chat->kind && strcmp(chat->kind, "channel") == 0)
        {
            wassup_error("WhatsApp channels are read-only");
        }
        else if (argc >= 3 &&
                 weechat_strcasecmp(argv[2], "-cancel") == 0)
        {
            wassup_chat_clear_edit_target(chat);
            wassup_printf("%sedit cancelled", weechat_prefix("network"));
        }
        else
        {
            request = wassup_request_new(wassup_account, "edittargets");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                json_object_object_add(request, "limit",
                                       json_object_new_int(20));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_forward(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else if (chat->kind && strcmp(chat->kind, "channel") == 0)
        {
            wassup_error("WhatsApp channels are read-only");
        }
        else
        {
            request = wassup_request_new(wassup_account, "forwardtargets");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                json_object_object_add(request, "limit",
                                       json_object_new_int(20));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_export(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else if (argc >= 3 &&
                 weechat_strcasecmp(argv[2], "txt") != 0 &&
                 weechat_strcasecmp(argv[2], "json") != 0 &&
                 weechat_strcasecmp(argv[2], "html") != 0)
        {
            wassup_error("usage: /cwassup export [txt|json|html]");
        }
        else
        {
            request = wassup_request_new(wassup_account, "export");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                if (argc >= 3)
                    json_object_object_add(request, "format",
                                           json_object_new_string(argv[2]));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_contacts(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)chat;
        wassup_contacts_add_mode = 0;
        request = wassup_request_new(wassup_account, "contacts");
        if (request)
        {
            wassup_request_send(wassup_account, request);
            wassup_printf("%sloading contacts...", weechat_prefix("network"));
        }
    return WEECHAT_RC_OK;
}

static int
cmd_info(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else
        {
            request = wassup_request_new(wassup_account, "info");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_pin(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)argc;
    (void)argv;
    (void)argv_eol;
        int pin = weechat_strcasecmp(cmd, "pin") == 0;

        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else if (chat->kind && strcmp(chat->kind, "channel") == 0)
        {
            wassup_error("WhatsApp channels are read-only");
        }
        else
        {
            wassup_pin_action = pin;
            request = wassup_request_new(wassup_account, "pintargets");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                json_object_object_add(request, "limit",
                                       json_object_new_int(20));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_download(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else
        {
            request = wassup_request_new(wassup_account, "mediatargets");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                json_object_object_add(request, "limit",
                                       json_object_new_int(20));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_delete(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
        }
        else if (chat->kind && strcmp(chat->kind, "channel") == 0)
        {
            wassup_error("WhatsApp channels are read-only");
        }
        else
        {
            request = wassup_request_new(wassup_account, "ownmessages");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                json_object_object_add(request, "limit",
                                       json_object_new_int(20));
                wassup_request_send(wassup_account, request);
            }
        }
    return WEECHAT_RC_OK;
}

static int
cmd_send(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv;
    (void)request;
        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
            return WEECHAT_RC_OK;
        }
        if (argc < 3)
            wassup_error("usage: /cwassup send <text>");
        else
        {
            wassup_chat_clear_reply_target(chat);
            wassup_chat_clear_edit_target(chat);
            wassup_chat_send_text(chat, argv_eol[2]);
        }
    return WEECHAT_RC_OK;
}

static int
cmd_react(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)argv_eol;
        int add = weechat_strcasecmp(cmd, "react") == 0;
        int id_arg = add ? 3 : 2;

        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
            return WEECHAT_RC_OK;
        }
        if (add && argc == 2)
        {
            request = wassup_request_new(wassup_account, "reactiontargets");
            if (request)
            {
                json_object_object_add(request, "chat",
                                       json_object_new_string(chat->jid));
                json_object_object_add(request, "limit",
                                       json_object_new_int(20));
                wassup_request_send(wassup_account, request);
            }
            return WEECHAT_RC_OK;
        }
        if ((add && argc < 3) || argc > id_arg + 1)
        {
            wassup_error("usage: %s", add ? "/cwassup react <emoji> [id]"
                                          : "/cwassup unreact [id]");
            return WEECHAT_RC_OK;
        }
        request = wassup_request_new(wassup_account, add ? "react" : "unreact");
        if (request)
        {
            char *expanded = add ? wassup_emoji_replace(argv[2]) : NULL;

            json_object_object_add(request, "chat", json_object_new_string(chat->jid));
            if (add)
                json_object_object_add(
                    request, "text",
                    json_object_new_string(expanded ? expanded : argv[2]));
            if (argc > id_arg)
                json_object_object_add(request, "message_id", json_object_new_string(argv[id_arg]));
            wassup_request_send(wassup_account, request);
            free(expanded);
        }
    return WEECHAT_RC_OK;
}

static int
cmd_upload(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
        char expanded[PATH_MAX];
        char absolute[PATH_MAX];
        const char *file;
        struct stat st;

        chat = wassup_command_chat(buffer);
        if (!chat)
        {
            wassup_error("run this in a WhatsApp chat buffer");
            return WEECHAT_RC_OK;
        }
        if (argc < 3)
        {
            wassup_error("usage: /cwassup upload <file> [caption]");
            return WEECHAT_RC_OK;
        }
        wassup_chat_clear_reply_target(chat);
        wassup_chat_clear_edit_target(chat);
        wassup_expand_path(argv[2], expanded, sizeof(expanded));
        file = realpath(expanded, absolute) ? absolute : expanded;
        if (stat(file, &st) != 0 || !S_ISREG(st.st_mode))
        {
            wassup_error("not a file: %s", file);
            return WEECHAT_RC_OK;
        }
        if (!wassup_ipc_is_connected())
        {
            wassup_error("not connected to weewassupd (run /cwassup connect)");
            return WEECHAT_RC_OK;
        }
        request = wassup_request_new(wassup_account, "upload");
        if (request)
        {
            struct json_object *id_obj = NULL;

            if (json_object_object_get_ex(request, "id", &id_obj) && id_obj)
                wassup_upload_id = json_object_get_int64(id_obj);
            json_object_object_add(request, "chat",
                                   json_object_new_string(chat->jid));
            json_object_object_add(request, "path",
                                   json_object_new_string(file));
            if (argc >= 4)
            {
                char *expanded = wassup_emoji_replace(argv_eol[3]);
                json_object_object_add(
                    request, "caption",
                    json_object_new_string(expanded ? expanded : argv_eol[3]));
                free(expanded);
            }
            wassup_request_send(wassup_account, request);
        }
    return WEECHAT_RC_OK;
}

static int
cmd_read(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)request;
        chat = wassup_command_chat(buffer);
        if (chat)
            wassup_chat_send_read(chat);
    return WEECHAT_RC_OK;
}

static int
cmd_quit(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)chat;
        request = wassup_request_new(wassup_account, "quit");
        if (request && wassup_request_send(wassup_account, request) == 0)
        {
            wassup_ipc_close();
            wassup_daemon_clear_pending();
            wassup_printf("%sstopped weewassupd", weechat_prefix("network"));
        }
    return WEECHAT_RC_OK;
}

static int
cmd_debug(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)chat;
    (void)request;
        int on = !weechat_config_boolean(wassup_config.look_debug);
        weechat_config_option_set(wassup_config.look_debug, on ? "on" : "off", 1);
        wassup_printf("%sdebug logging %s", weechat_prefix("network"),
                      on ? "on" : "off");
    return WEECHAT_RC_OK;
}

static int
cmd_version(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)cmd;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)chat;
        wassup_printf("%sweewassup %s", weechat_prefix("network"),
                      WEEWASSUP_VERSION);
        if (wassup_ipc_is_connected())
        {
            request = wassup_request_new(wassup_account, "version");
            if (request)
                wassup_request_send(wassup_account, request);
        }
    return WEECHAT_RC_OK;
}

static int
cmd_help(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)cmd;
    (void)chat;
    (void)request;
    wassup_cmd_help();
    return WEECHAT_RC_OK;
}

static char wassup_groupset_chat[256];

static int
wassup_poll_form_submit(const struct wassup_form_field *fields, size_t count,
                        void *data, char *error, size_t error_size)
{
    struct json_object *request;
    struct json_object *options;
    char raw[512];
    char *save = NULL;
    char *token;
    int max_selections;

    (void)data;
    if (count < 2 || !fields[0].value[0] || !fields[1].value[0])
    {
        snprintf(error, error_size,
                 "question and at least two options are required");
        return -1;
    }
    max_selections = (count >= 3 && fields[2].value[0])
                         ? atoi(fields[2].value)
                         : 1;
    request = wassup_request_new(wassup_account, "poll");
    if (!request)
    {
        snprintf(error, error_size, "cannot build request");
        return -1;
    }
    json_object_object_add(request, "chat",
                           json_object_new_string(wassup_poll_chat));
    json_object_object_add(request, "text",
                           json_object_new_string(fields[0].value));
    json_object_object_add(request, "max_selections",
                           json_object_new_int(max_selections));
    options = json_object_new_array();
    if (!options)
    {
        json_object_put(request);
        snprintf(error, error_size, "out of memory");
        return -1;
    }
    snprintf(raw, sizeof(raw), "%s", fields[1].value);
    for (token = strtok_r(raw, ",", &save); token;
         token = strtok_r(NULL, ",", &save))
    {
        wassup_trim_whitespace(token);
        if (token[0])
            json_object_array_add(options,
                                  json_object_new_string(token));
    }
    if (json_object_array_length(options) < 2)
    {
        json_object_put(options);
        json_object_put(request);
        snprintf(error, error_size, "at least two options are required");
        return -1;
    }
    json_object_object_add(request, "options", options);
    wassup_request_send(wassup_account, request);
    return 0;
}

static int
wassup_groupset_form_submit(const struct wassup_form_field *fields,
                            size_t count, void *data, char *error,
                            size_t error_size)
{
    static const char *names[] = {
        "name", "description", "locked", "announce", "expire", "photo",
    };
    size_t i;
    int sent = 0;

    (void)data;
    (void)error;
    (void)error_size;
    for (i = 0; i < count && i < sizeof(names) / sizeof(names[0]); i++)
    {
        struct json_object *request;

        if (!fields[i].value[0])
            continue;
        request = wassup_request_new(wassup_account, "groupset");
        if (!request)
            continue;
        json_object_object_add(request, "chat",
                               json_object_new_string(wassup_groupset_chat));
        json_object_object_add(request, "state",
                               json_object_new_string(names[i]));
        json_object_object_add(request, "text",
                               json_object_new_string(fields[i].value));
        wassup_request_send(wassup_account, request);
        sent++;
    }
    if (!sent)
    {
        snprintf(error, error_size, "nothing to change");
        return -1;
    }
    return 0;
}

static int
cmd_poll(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
    chat = wassup_command_chat(buffer);
    if (!chat)
    {
        wassup_error("run this in a WhatsApp chat buffer");
        return WEECHAT_RC_OK;
    }
    if (chat->kind && strcmp(chat->kind, "channel") == 0)
    {
        wassup_error("WhatsApp channels are read-only");
        return WEECHAT_RC_OK;
    }
    snprintf(wassup_poll_chat, sizeof(wassup_poll_chat), "%s", chat->jid);
    if (argc < 4)
    {
        struct wassup_form_field fields[3];

        memset(fields, 0, sizeof(fields));
        snprintf(fields[0].label, sizeof(fields[0].label), "Question");
        if (argc >= 3)
            snprintf(fields[0].value, sizeof(fields[0].value), "%s", argv[2]);
        snprintf(fields[1].label, sizeof(fields[1].label),
                 "Options (comma-separated)");
        snprintf(fields[2].label, sizeof(fields[2].label),
                 "Max selections (default 1)");
        if (!wassup_form_open("poll", "Create a poll", fields, 3,
                              &wassup_poll_form_submit, NULL, NULL))
            wassup_error("could not open the poll form");
        return WEECHAT_RC_OK;
    }
    request = wassup_request_new(wassup_account, "poll");
    if (request)
    {
        struct json_object *options = json_object_new_array();
        char raw[512];
        char *save = NULL;
        char *token;

        json_object_object_add(request, "chat",
                               json_object_new_string(chat->jid));
        json_object_object_add(request, "text",
                               json_object_new_string(argv[2]));
        json_object_object_add(request, "max_selections",
                               json_object_new_int(argc >= 5 ? atoi(argv[4])
                                                             : 1));
        snprintf(raw, sizeof(raw), "%s", argv[3]);
        for (token = strtok_r(raw, ",", &save); token;
             token = strtok_r(NULL, ",", &save))
        {
            wassup_trim_whitespace(token);
            if (token[0] && options)
                json_object_array_add(options,
                                      json_object_new_string(token));
        }
        if (options)
            json_object_object_add(request, "options", options);
        wassup_request_send(wassup_account, request);
    }
    return WEECHAT_RC_OK;
}

static int
cmd_vote(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
    chat = wassup_command_chat(buffer);
    if (!chat)
    {
        wassup_error("run this in a WhatsApp chat buffer");
        return WEECHAT_RC_OK;
    }
    if (argc >= 4)
    {
        struct json_object *options;
        int i;

        request = wassup_request_new(wassup_account, "vote");
        if (!request)
            return WEECHAT_RC_OK;
        json_object_object_add(request, "chat",
                               json_object_new_string(chat->jid));
        json_object_object_add(request, "message_id",
                               json_object_new_string(argv[2]));
        options = json_object_new_array();
        for (i = 3; i < argc; i++)
        {
            if (options)
                json_object_array_add(options,
                                      json_object_new_string(argv[i]));
        }
        if (options)
            json_object_object_add(request, "options", options);
        wassup_request_send(wassup_account, request);
        return WEECHAT_RC_OK;
    }
    request = wassup_request_new(wassup_account, "polltargets");
    if (request)
    {
        json_object_object_add(request, "chat",
                               json_object_new_string(chat->jid));
        json_object_object_add(request, "limit",
                               json_object_new_int(20));
        wassup_request_send(wassup_account, request);
    }
    return WEECHAT_RC_OK;
}

static int
cmd_star(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;
    const char *action;
    const char *targets;

    (void)argv_eol;
    if (weechat_strcasecmp(cmd, "star") == 0)
    {
        action = "star";
        targets = "startargets";
    }
    else
    {
        action = "unstar";
        targets = "startargets";
    }
    chat = wassup_command_chat(buffer);
    if (!chat)
    {
        wassup_error("run this in a WhatsApp chat buffer");
        return WEECHAT_RC_OK;
    }
    if (argc >= 3)
    {
        request = wassup_request_new(wassup_account, action);
        if (request)
        {
            json_object_object_add(request, "chat",
                                   json_object_new_string(chat->jid));
            json_object_object_add(request, "message_id",
                                   json_object_new_string(argv[2]));
            wassup_request_send(wassup_account, request);
        }
        return WEECHAT_RC_OK;
    }
    snprintf(wassup_flag_chat, sizeof(wassup_flag_chat), "%s", chat->jid);
    snprintf(wassup_flag_cmd, sizeof(wassup_flag_cmd), "%s", action);
    request = wassup_request_new(wassup_account, targets);
    if (request)
    {
        json_object_object_add(request, "chat",
                               json_object_new_string(chat->jid));
        json_object_object_add(request, "limit",
                               json_object_new_int(20));
        wassup_request_send(wassup_account, request);
    }
    return WEECHAT_RC_OK;
}

static int
cmd_keep(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;
    const char *action;

    (void)argv_eol;
    action = weechat_strcasecmp(cmd, "keep") == 0 ? "keep" : "unkeep";
    chat = wassup_command_chat(buffer);
    if (!chat)
    {
        wassup_error("run this in a WhatsApp chat buffer");
        return WEECHAT_RC_OK;
    }
    if (argc >= 3)
    {
        request = wassup_request_new(wassup_account, action);
        if (request)
        {
            json_object_object_add(request, "chat",
                                   json_object_new_string(chat->jid));
            json_object_object_add(request, "message_id",
                                   json_object_new_string(argv[2]));
            wassup_request_send(wassup_account, request);
        }
        return WEECHAT_RC_OK;
    }
    snprintf(wassup_flag_chat, sizeof(wassup_flag_chat), "%s", chat->jid);
    snprintf(wassup_flag_cmd, sizeof(wassup_flag_cmd), "%s", action);
    request = wassup_request_new(wassup_account, "keeptargets");
    if (request)
    {
        json_object_object_add(request, "chat",
                               json_object_new_string(chat->jid));
        json_object_object_add(request, "limit",
                               json_object_new_int(20));
        wassup_request_send(wassup_account, request);
    }
    return WEECHAT_RC_OK;
}

static int
cmd_flagged(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)argc;
    (void)argv;
    (void)argv_eol;
    chat = wassup_command_chat(buffer);
    if (!chat)
    {
        wassup_error("run this in a WhatsApp chat buffer");
        return WEECHAT_RC_OK;
    }
    request = wassup_request_new(
        wassup_account,
        weechat_strcasecmp(cmd, "starred") == 0 ? "starred" : "kept");
    if (request)
    {
        json_object_object_add(request, "chat",
                               json_object_new_string(chat->jid));
        json_object_object_add(request, "limit",
                               json_object_new_int(50));
        wassup_request_send(wassup_account, request);
    }
    return WEECHAT_RC_OK;
}

static int
cmd_pinchat(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)argc;
    (void)argv;
    (void)argv_eol;
    chat = wassup_command_chat(buffer);
    if (!chat)
    {
        wassup_error("run this in a WhatsApp chat buffer");
        return WEECHAT_RC_OK;
    }
    request = wassup_request_new(
        wassup_account,
        weechat_strcasecmp(cmd, "pinchat") == 0 ? "pinchat" : "unpinchat");
    if (request)
    {
        json_object_object_add(request, "chat",
                               json_object_new_string(chat->jid));
        wassup_request_send(wassup_account, request);
    }
    return WEECHAT_RC_OK;
}

static int
cmd_follow(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;
    int follow = weechat_strcasecmp(cmd, "follow") == 0;

    (void)argv;
    if (follow)
    {
        if (argc < 3)
        {
            wassup_error("usage: /cwassup follow "
                         "<whatsapp.com/channel link, invite code or @newsletter JID>");
            return WEECHAT_RC_OK;
        }
        request = wassup_request_new(wassup_account, "follow");
        if (request)
        {
            json_object_object_add(request, "text",
                                   json_object_new_string(argv_eol[2]));
            wassup_request_send(wassup_account, request);
        }
        return WEECHAT_RC_OK;
    }
    chat = wassup_command_chat(buffer);
    if (argc < 3 && (!chat || !chat->kind ||
                     strcmp(chat->kind, "channel") != 0))
    {
        wassup_error("usage: /cwassup unfollow [<link|code|jid>] "
                     "(or run it in a channel buffer)");
        return WEECHAT_RC_OK;
    }
    request = wassup_request_new(wassup_account, "unfollow");
    if (request)
    {
        if (chat && chat->kind && strcmp(chat->kind, "channel") == 0)
            json_object_object_add(request, "chat",
                                   json_object_new_string(chat->jid));
        if (argc >= 3)
            json_object_object_add(request, "text",
                                   json_object_new_string(argv_eol[2]));
        wassup_request_send(wassup_account, request);
    }
    return WEECHAT_RC_OK;
}

static int
cmd_groupset(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    chat = wassup_command_chat(buffer);
    if (!chat || !chat->kind || strcmp(chat->kind, "group") != 0)
    {
        wassup_error("run this in a group buffer");
        return WEECHAT_RC_OK;
    }
    if (argc >= 4)
    {
        request = wassup_request_new(wassup_account, "groupset");
        if (request)
        {
            json_object_object_add(request, "chat",
                                   json_object_new_string(chat->jid));
            json_object_object_add(request, "state",
                                   json_object_new_string(argv[2]));
            json_object_object_add(request, "text",
                                   json_object_new_string(argv_eol[3]));
            wassup_request_send(wassup_account, request);
        }
        return WEECHAT_RC_OK;
    }
    if (argc >= 3)
    {
        /* A field with no value clears it (description) or errors in the
         * daemon for the others. */
        request = wassup_request_new(wassup_account, "groupset");
        if (request)
        {
            json_object_object_add(request, "chat",
                                   json_object_new_string(chat->jid));
            json_object_object_add(request, "state",
                                   json_object_new_string(argv[2]));
            json_object_object_add(request, "text",
                                   json_object_new_string(""));
            wassup_request_send(wassup_account, request);
        }
        return WEECHAT_RC_OK;
    }
    {
        struct wassup_form_field fields[6];

        snprintf(wassup_groupset_chat, sizeof(wassup_groupset_chat), "%s",
                 chat->jid);
        memset(fields, 0, sizeof(fields));
        snprintf(fields[0].label, sizeof(fields[0].label), "Group name");
        snprintf(fields[1].label, sizeof(fields[1].label), "Description");
        snprintf(fields[2].label, sizeof(fields[2].label),
                 "Locked (on/off, blank = unchanged)");
        snprintf(fields[3].label, sizeof(fields[3].label),
                 "Announce only (on/off, blank = unchanged)");
        snprintf(fields[4].label, sizeof(fields[4].label),
                 "Disappearing timer (off|24h|7d|90d, blank = unchanged)");
        snprintf(fields[5].label, sizeof(fields[5].label),
                 "Group photo JPEG path (blank = unchanged, remove = clear)");
        if (!wassup_form_open("groupset", "Group settings", fields, 6,
                              &wassup_groupset_form_submit, NULL, NULL))
            wassup_error("could not open the group settings form");
    }
    return WEECHAT_RC_OK;
}

static int
cmd_location(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;
    char *end = NULL;
    double lat, lng;

    (void)cmd;
    chat = wassup_command_chat(buffer);
    if (!chat)
    {
        wassup_error("run this in a WhatsApp chat buffer");
        return WEECHAT_RC_OK;
    }
    if (argc < 4)
    {
        wassup_error("usage: /cwassup location <lat> <lng> [name]");
        return WEECHAT_RC_OK;
    }
    lat = strtod(argv[2], &end);
    if (!end || *end != '\0')
    {
        wassup_error("invalid latitude '%s'", argv[2]);
        return WEECHAT_RC_OK;
    }
    lng = strtod(argv[3], &end);
    if (!end || *end != '\0')
    {
        wassup_error("invalid longitude '%s'", argv[3]);
        return WEECHAT_RC_OK;
    }
    request = wassup_request_new(wassup_account, "location");
    if (request)
    {
        json_object_object_add(request, "chat",
                               json_object_new_string(chat->jid));
        json_object_object_add(request, "lat", json_object_new_double(lat));
        json_object_object_add(request, "lng", json_object_new_double(lng));
        if (argc >= 5)
            json_object_object_add(request, "text",
                                   json_object_new_string(argv_eol[4]));
        wassup_request_send(wassup_account, request);
    }
    return WEECHAT_RC_OK;
}

static int
cmd_contact(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    chat = wassup_command_chat(buffer);
    if (!chat)
    {
        wassup_error("run this in a WhatsApp chat buffer");
        return WEECHAT_RC_OK;
    }
    if (argc < 3)
    {
        wassup_error("usage: /cwassup contact <phone> [name]");
        return WEECHAT_RC_OK;
    }
    request = wassup_request_new(wassup_account, "contact");
    if (request)
    {
        json_object_object_add(request, "chat",
                               json_object_new_string(chat->jid));
        json_object_object_add(request, "phone",
                               json_object_new_string(argv[2]));
        json_object_object_add(request, "text",
                               json_object_new_string(argc >= 4
                                                          ? argv_eol[3]
                                                          : argv[2]));
        wassup_request_send(wassup_account, request);
    }
    return WEECHAT_RC_OK;
}

static int
cmd_sticker(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)cmd;
    (void)argv_eol;
    chat = wassup_command_chat(buffer);
    if (!chat)
    {
        wassup_error("run this in a WhatsApp chat buffer");
        return WEECHAT_RC_OK;
    }
    if (argc < 3)
    {
        wassup_error("usage: /cwassup sticker <file.webp>");
        return WEECHAT_RC_OK;
    }
    {
        char expanded[PATH_MAX];
        char absolute[PATH_MAX];
        const char *file;
        struct stat st;

        wassup_expand_path(argv[2], expanded, sizeof(expanded));
        file = realpath(expanded, absolute) ? absolute : expanded;
        if (stat(file, &st) != 0 || !S_ISREG(st.st_mode))
        {
            wassup_error("not a file: %s", file);
            return WEECHAT_RC_OK;
        }
        request = wassup_request_new(wassup_account, "sticker");
        if (request)
        {
            json_object_object_add(request, "chat",
                                   json_object_new_string(chat->jid));
            json_object_object_add(request, "path",
                                   json_object_new_string(file));
            wassup_request_send(wassup_account, request);
        }
    }
    return WEECHAT_RC_OK;
}

static int
cmd_uploadcancel(const struct t_wassup_cmd_ctx *ctx)
{
    struct t_gui_buffer *buffer = ctx->buffer;
    int argc = ctx->argc;
    char **argv = ctx->argv, **argv_eol = ctx->argv_eol;
    const char *cmd = argv[1];
    struct t_wassup_chat *chat = NULL;
    struct json_object *request = NULL;

    (void)buffer;
    (void)argc;
    (void)argv;
    (void)argv_eol;
    (void)cmd;
    (void)chat;
    request = wassup_request_new(wassup_account, "upload_cancel");
    if (request)
    {
        json_object_object_add(request, "upload_id",
                               json_object_new_int64(wassup_upload_id));
        wassup_request_send(wassup_account, request);
    }
    return WEECHAT_RC_OK;
}

static int
wassup_command_cb(const void *pointer, void *data, struct t_gui_buffer *buffer,
                  int argc, char **argv, char **argv_eol)
{
    struct t_wassup_cmd_ctx ctx;
    size_t i;

    (void)pointer;
    (void)data;
    if (!wassup_account)
        return WEECHAT_RC_OK;
    if (argc < 2)
    {
        wassup_cmd_help();
        return WEECHAT_RC_OK;
    }
    ctx.buffer = buffer;
    ctx.argc = argc;
    ctx.argv = argv;
    ctx.argv_eol = argv_eol;
    for (i = 0; i < sizeof(wassup_commands) / sizeof(wassup_commands[0]); i++)
    {
        if (weechat_strcasecmp(argv[1], wassup_commands[i].name) == 0)
            return wassup_commands[i].handler(&ctx);
    }
    wassup_error("unknown command '%s' (try /cwassup help)", argv[1]);
    return WEECHAT_RC_OK;
}

static int
wassup_config_reload_cb(const void *pointer, void *data,
                        struct t_config_file *config_file)
{
    (void)pointer;
    (void)data;
    return weechat_config_read(config_file);
}

static void
wassup_config_init(void)
{
    wassup_config.file = weechat_config_new("weewassup",
                                            &wassup_config_reload_cb,
                                            NULL, NULL);
    if (!wassup_config.file)
        return;

    wassup_config.section_daemon = weechat_config_new_section(
        wassup_config.file, "daemon", 1, 1,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
        NULL, NULL, NULL, NULL, NULL, NULL);
    wassup_config.section_look = weechat_config_new_section(
        wassup_config.file, "look", 1, 1,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
        NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.daemon_path = weechat_config_new_option(
        wassup_config.file, wassup_config.section_daemon,
        "path", "string",
        "Path to the weewassupd binary (looked up in PATH when no '/')",
        NULL, 0, 0, "weewassupd", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.daemon_socket = weechat_config_new_option(
        wassup_config.file, wassup_config.section_daemon,
        "socket", "string",
        "Unix socket for weewassupd (empty = $XDG_RUNTIME_DIR/weewassup/weewassup.sock)",
        NULL, 0, 0, "", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.daemon_state_dir = weechat_config_new_option(
        wassup_config.file, wassup_config.section_daemon,
        "state_dir", "string",
        "weewassupd state directory (empty = $XDG_DATA_HOME/weewassup)",
        NULL, 0, 0, "", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.daemon_auto_start = weechat_config_new_option(
        wassup_config.file, wassup_config.section_daemon,
        "auto_start", "boolean",
        "Start weewassupd automatically when /cwassup connect needs it",
        NULL, 0, 0, "on", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.daemon_auto_connect = weechat_config_new_option(
        wassup_config.file, wassup_config.section_daemon,
        "auto_connect", "boolean",
        "Connect on plugin load (respects WeeChat -a / auto_connect=off)",
        NULL, 0, 0, "on", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_history_count = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "history_count", "integer",
        "Local history messages to load into a chat buffer",
        NULL, 1, 1000, "100", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_debug = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "debug", "boolean",
        "Log raw JSON traffic in the WhatsApp server buffer",
        NULL, 0, 0, "off", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_read_on_focus = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "read_on_focus", "boolean",
        "Send read receipts when a chat is focused",
        NULL, 0, 0, "on", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_icat_enabled = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "icat_enabled", "boolean",
        "Preview images and video first frames via /icat (weechat-icat); "
        "click a preview or [file] line to open it with xdg-open",
        NULL, 0, 0, "on", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_icat_history_media = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "icat_history_media", "boolean",
        "Download not-yet-downloaded image/video media from loaded "
        "history (newest 20, videos up to 32 MiB) so previews can render; "
        "previews then appear at the buffer end as downloads land",
        NULL, 0, 0, "on", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_create_buffers = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "create_buffers", "boolean",
        "Create a WeeChat buffer for every known chat on login "
        "(history still loads only when focused)",
        NULL, 0, 0, "on", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_hide_after_days = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "hide_after_days", "integer",
        "Hide known-chat buffers with no activity for this many days "
        "(0 = never hide); a new message or /cwassup open unhides",
        NULL, 0, 3650, "30", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_color_nick = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "color_nick", "color",
        "Color for other people's nicknames",
        NULL, 0, 0, "cyan", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_color_self = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "color_self", "color",
        "Color for your own nickname",
        NULL, 0, 0, "green", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_color_system = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "color_system", "color",
        "Color for system notices",
        NULL, 0, 0, "gray", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_color_error = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "color_error", "color",
        "Color for errors",
        NULL, 0, 0, "red", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_presence_auto_subscribe = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "presence_auto_subscribe", "integer",
        "Recent direct chats to auto-subscribe for presence on connect "
        "(0 = none, focused chats are always subscribed)",
        NULL, 0, 500, "15", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_media_max_age_days = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "media_max_age_days", "integer",
        "Delete downloaded media older than this many days (0 = keep); "
        "message rows are kept, the phone is not touched",
        NULL, 0, 3650, "0", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_media_max_size_mib = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "media_max_size_mib", "integer",
        "Total cap for downloaded media in MiB, oldest pruned first "
        "(0 = unlimited)",
        NULL, 0, 1000000, "0", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    wassup_config.look_notify_policy = weechat_config_new_option(
        wassup_config.file, wassup_config.section_look,
        "notify_policy", "string",
        "Notification policy for incoming messages: all, mentions "
        "(only direct mentions notify) or off",
        NULL, 0, 0, "all", NULL, 0,
        NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

    weechat_config_read(wassup_config.file);
}

static void
wassup_config_free(void)
{
    if (wassup_config.file)
    {
        weechat_config_free(wassup_config.file);
        wassup_config.file = NULL;
    }
}

/* Relay WeeChat's typing plugin state to WhatsApp. The typing plugin only
 * emits these signals when typing.look.enabled_self is on. */
static int
wassup_typing_self_cb(const void *pointer, void *data, const char *signal,
                      const char *type_data, void *signal_data)
{
    struct t_gui_buffer *buffer = (struct t_gui_buffer *)signal_data;
    struct t_wassup_chat *chat;
    struct json_object *request;
    const char *state = "paused";

    (void)pointer;
    (void)data;
    (void)type_data;
    if (wassup_unloading || !wassup_account || !buffer || !signal)
        return WEECHAT_RC_OK;
    chat = wassup_chat_from_buffer(buffer);
    if (!chat)
        return WEECHAT_RC_OK;
    if (chat->kind && strcmp(chat->kind, "channel") == 0)
        return WEECHAT_RC_OK;
    if (strcmp(signal, "typing_self_typing") == 0)
        state = "composing";
    request = wassup_request_new(wassup_account, "typing");
    if (!request)
        return WEECHAT_RC_OK;
    json_object_object_add(request, "chat", json_object_new_string(chat->jid));
    json_object_object_add(request, "state", json_object_new_string(state));
    wassup_request_send(wassup_account, request);
    return WEECHAT_RC_OK;
}

/* Picker key bindings dispatch through this command. */
static int
wassup_picker_nav_cb(const void *pointer, void *data,
                     struct t_gui_buffer *buffer, int argc, char **argv,
                     char **argv_eol)
{
    (void)pointer;
    (void)data;
    (void)buffer;
    (void)argv_eol;
    if (argc >= 2)
        wassup_picker_nav(argv[1]);
    return WEECHAT_RC_OK_EAT;
}

/* Nicklist click: open the matching WhatsApp chat on our server buffer, and
 * fall back to the normal /query behaviour elsewhere. */
static char *wassup_saved_nick_click;

static int
wassup_nick_cb(const void *pointer, void *data, struct t_gui_buffer *buffer,
               int argc, char **argv, char **argv_eol)
{
    const char *nick = NULL;
    struct t_gui_buffer *current = weechat_current_buffer();
    const char *full_name;

    (void)pointer;
    (void)data;
    (void)buffer;
    if (argc >= 3)
        nick = argv_eol[2];
    else if (argc >= 2)
        nick = argv[1];
    if (!nick || !nick[0])
        return WEECHAT_RC_OK_EAT;

    full_name = current ? weechat_buffer_get_string(current, "full_name") : NULL;
    if (full_name &&
        strcmp(full_name, "weewassup.server.default") == 0)
    {
        struct t_wassup_chat *chat = wassup_find_chat(nick);

        if (chat)
            wassup_cmd_open(chat->jid);
        else
            wassup_error("no chat matching '%s'", nick);
    }
    else
    {
        char command[512];

        snprintf(command, sizeof(command), "/query %s", nick);
        weechat_command(NULL, command);
    }
    return WEECHAT_RC_OK_EAT;
}

static void
wassup_bind_nick_click(void)
{
    struct t_config_option *option;
    const char *current;

    option = weechat_config_get(
        "weechat.key_mouse.@item(buffer_nicklist):button1");
    if (option)
    {
        current = weechat_config_string(option);
        free(wassup_saved_nick_click);
        wassup_saved_nick_click = current ? strdup(current) : NULL;
    }
    if (!wassup_saved_nick_click)
        wassup_saved_nick_click = strdup(
            "/window ${_window_number};/query ${nick}");
    weechat_command(NULL, "/key bindctxt mouse "
                         "@item(buffer_nicklist):button1 "
                         "/cwassup-nick ${nick}");
}

static void
wassup_unbind_nick_click(void)
{
    char command[1024];

    if (wassup_saved_nick_click)
    {
        snprintf(command, sizeof(command),
                 "/key bindctxt mouse @item(buffer_nicklist):button1 %s",
                 wassup_saved_nick_click);
        weechat_command(NULL, command);
        free(wassup_saved_nick_click);
        wassup_saved_nick_click = NULL;
    }
}

static void
wassup_completion_add(struct t_gui_completion *completion, const char *text)
{
    char *copy;
    size_t i, len;

    if (!text || !text[0])
        return;
    copy = strdup(text);
    if (!copy)
        return;
    len = strlen(copy);
    for (i = 0; i < len; i++)
    {
        unsigned char c = (unsigned char)copy[i];

        if (c < 32 || c == 127)
            copy[i] = ' ';
    }
    wassup_utf8_fix(copy);
    wassup_trim_whitespace(copy);
    if (copy[0])
        weechat_completion_list_add(completion, copy, 0,
                                    WEECHAT_LIST_POS_SORT);
    free(copy);
}

static int
wassup_chats_complete_cb(const void *pointer, void *data,
                         const char *completion_item,
                         struct t_gui_buffer *buffer,
                         struct t_gui_completion *completion)
{
    struct t_wassup_chat *chat;

    (void)pointer;
    (void)data;
    (void)completion_item;
    (void)buffer;
    if (!wassup_account)
        return WEECHAT_RC_OK;
    for (chat = wassup_account->chats; chat; chat = chat->next_chat)
    {
        if (chat->name && chat->name[0])
            wassup_completion_add(completion, chat->name);
        if (chat->jid && chat->jid[0] &&
            (!chat->name || strcmp(chat->name, chat->jid) != 0))
            wassup_completion_add(completion, chat->jid);
    }
    return WEECHAT_RC_OK;
}

/* Group participants seen via /cwassup members, used to complete
 * add/remove/promote/demote arguments. */
struct wassup_participant_cache
{
    char *jid;
    char *name;
    struct wassup_participant_cache *next;
};

static struct wassup_participant_cache *wassup_participants;

static void
wassup_participants_clear(void)
{
    struct wassup_participant_cache *next;

    while (wassup_participants)
    {
        next = wassup_participants->next;
        free(wassup_participants->jid);
        free(wassup_participants->name);
        free(wassup_participants);
        wassup_participants = next;
    }
}

static void
wassup_participants_add(const char *jid, const char *name)
{
    struct wassup_participant_cache *entry;

    if (!jid || !jid[0])
        return;
    for (entry = wassup_participants; entry; entry = entry->next)
    {
        if (strcmp(entry->jid, jid) == 0)
        {
            if (name && name[0])
            {
                free(entry->name);
                entry->name = strdup(name);
            }
            return;
        }
    }
    entry = calloc(1, sizeof(*entry));
    if (!entry)
        return;
    entry->jid = strdup(jid);
    entry->name = strdup((name && name[0]) ? name : jid);
    if (!entry->jid || !entry->name)
    {
        free(entry->jid);
        free(entry->name);
        free(entry);
        return;
    }
    entry->next = wassup_participants;
    wassup_participants = entry;
}

static int
wassup_participants_complete_cb(const void *pointer, void *data,
                                const char *completion_item,
                                struct t_gui_buffer *buffer,
                                struct t_gui_completion *completion)
{
    struct wassup_participant_cache *entry;

    (void)pointer;
    (void)data;
    (void)completion_item;
    (void)buffer;
    for (entry = wassup_participants; entry; entry = entry->next)
    {
        if (entry->name && entry->name[0])
            wassup_completion_add(completion, entry->name);
        if (entry->jid && entry->jid[0] &&
            (!entry->name || strcmp(entry->name, entry->jid) != 0))
            wassup_completion_add(completion, entry->jid);
    }
    return WEECHAT_RC_OK;
}

static int
wassup_emojis_complete_cb(const void *pointer, void *data,
                          const char *completion_item,
                          struct t_gui_buffer *buffer,
                          struct t_gui_completion *completion)
{
    (void)pointer;
    (void)data;
    (void)completion_item;
    (void)buffer;
    wassup_emoji_completion(completion);
    return WEECHAT_RC_OK;
}

static char *
wassup_build_command_completion(void)
{
    const size_t count = sizeof(wassup_commands) / sizeof(wassup_commands[0]);
    size_t i, size = 1, used = 0;
    char *completion;

    for (i = 0; i < count; i++)
    {
        size += strlen(wassup_commands[i].name);
        if (wassup_commands[i].completion &&
            wassup_commands[i].completion[0])
            size += 1 + strlen(wassup_commands[i].completion);
        if (i > 0)
            size += 4; /* " || " */
    }
    completion = malloc(size);
    if (!completion)
        return NULL;
    completion[0] = '\0';
    for (i = 0; i < count; i++)
    {
        int written = snprintf(completion + used, size - used, "%s%s%s%s",
                               (i > 0) ? " || " : "",
                               wassup_commands[i].name,
                               (wassup_commands[i].completion &&
                                wassup_commands[i].completion[0])
                                   ? " "
                                   : "",
                               (wassup_commands[i].completion &&
                                wassup_commands[i].completion[0])
                                   ? wassup_commands[i].completion
                                   : "");
        if (written < 0)
            break;
        used += (size_t)written;
    }
    return completion;
}

static char *
wassup_build_command_args(void)
{
    const size_t count = sizeof(wassup_commands) / sizeof(wassup_commands[0]);
    size_t i, size = 1, used = 0;
    char *args;

    for (i = 0; i < count; i++)
    {
        size += strlen(wassup_commands[i].name);
        if (wassup_commands[i].usage && wassup_commands[i].usage[0])
            size += 1 + strlen(wassup_commands[i].usage);
        if (i > 0)
            size += 1; /* "|" */
    }
    args = malloc(size);
    if (!args)
        return NULL;
    args[0] = '\0';
    for (i = 0; i < count; i++)
    {
        int written = snprintf(args + used, size - used, "%s%s%s%s",
                               (i > 0) ? "|" : "",
                               wassup_commands[i].name,
                               (wassup_commands[i].usage &&
                                wassup_commands[i].usage[0])
                                   ? " "
                                   : "",
                               (wassup_commands[i].usage &&
                                wassup_commands[i].usage[0])
                                   ? wassup_commands[i].usage
                                   : "");
        if (written < 0)
            break;
        used += (size_t)written;
    }
    return args;
}

int
weechat_plugin_init(struct t_weechat_plugin *plugin, int argc, char *argv[])
{
    struct t_config_option *history_count;
    char *command_completion;
    char *command_args;

    (void)argc;
    (void)argv;

    weechat_plugin = plugin;
    wassup_config_init();

    wassup_account = calloc(1, sizeof(*wassup_account));
    if (!wassup_account)
        return WEECHAT_RC_ERROR;
    wassup_account->name = strdup("default");
    wassup_account->state = strdup("idle");
    wassup_account->me = strdup("");
    if (!wassup_account->name || !wassup_account->state ||
        !wassup_account->me)
        return WEECHAT_RC_ERROR;

    wassup_server_buffer_create(wassup_account);
    wassup_chat_hook_switch();
    wassup_emoji_load();
    weechat_hook_signal("typing_self_typing", &wassup_typing_self_cb, NULL, NULL);
    weechat_hook_signal("typing_self_paused", &wassup_typing_self_cb, NULL, NULL);
    weechat_hook_signal("typing_self_cleared", &wassup_typing_self_cb, NULL, NULL);
    weechat_hook_signal("typing_self_sent", &wassup_typing_self_cb, NULL, NULL);
    wassup_preview_init();

    weechat_hook_hsignal("weewassup_open_file", &wassup_open_file_cb,
                         NULL, NULL);
    {
        struct t_hashtable *keys;

        keys = weechat_hashtable_new(8, WEECHAT_HASHTABLE_STRING,
                                     WEECHAT_HASHTABLE_STRING, NULL, NULL);
        if (keys)
        {
            weechat_hashtable_set(keys, "__quiet", "1");
            weechat_hashtable_set(keys, "@chat(weewassup.*):button1",
                                  "hsignal:weewassup_open_file");
            weechat_key_bind("mouse", keys);
            weechat_hashtable_free(keys);
        }
    }

    /* Keep natural ordering even if a user lowers the option. */
    history_count = wassup_config.look_history_count;
    (void)history_count;

    weechat_hook_command(
        "cwassup-nick",
        "Open a WhatsApp chat from the server nicklist",
        "nick",
        "nick: nicklist entry name",
        "%(nicks)",
        &wassup_nick_cb, NULL, NULL);

    weechat_hook_completion("wassup_chats", "WhatsApp chat names and JIDs",
                            &wassup_chats_complete_cb, NULL, NULL);
    weechat_hook_completion("wassup_emojis", "weemoji shortcodes",
                            &wassup_emojis_complete_cb, NULL, NULL);
    weechat_hook_completion("wassup_participants",
                            "Known group participant names and JIDs",
                            &wassup_participants_complete_cb, NULL, NULL);

    weechat_hook_command(
        "cwassup-picker-nav",
        "Navigate the weewassup picker",
        "up|down|enter|quit",
        "up:    Move selection up\n"
        "down:  Move selection down\n"
        "enter: Select the current entry\n"
        "quit:  Close the picker",
        "up|down|enter|quit",
        &wassup_picker_nav_cb, NULL, NULL);

    command_completion = wassup_build_command_completion();
    command_args = wassup_build_command_args();

    weechat_hook_command(
        "cwassup",
        "WhatsApp commands",
        command_args ? command_args : "help",
        "connect:      Start weewassupd and connect to WhatsApp\n"
        "reconnect:    Reconnect the WhatsApp websocket\n"
        "disconnect:   Drop the websocket but keep the paired session\n"
        "logout -yes:  Unlink this device and delete the local session\n"
        "pair:         Pair with a phone number instead of a QR code\n"
        "status:       Connection and local history status\n"
        "chats:        List known chats\n"
        "names:        Refresh DM display names from contacts\n"
        "contacts:     Pick a contact to start a chat\n"
        "syncstate:    Re-sync deleted/muted/archived chat state\n"
        "open:         Open a chat, pick from matches, or start a DM\n"
        "history:      Load local history into the current chat\n"
        "more:         Load older local history into the current chat\n"
        "search:       Search local messages, in the current chat or with -all\n"
        "resync:       Re-fetch recent history from the phone\n"
        "reparse:      Re-parse stored raw messages locally\n"
        "create:       Create a group, or open the guided form\n"
        "join:         Join a group from a chat.whatsapp.com link\n"
        "invite:       Show the group invite link; -reset revokes the old one\n"
        "add:          Add members to the current group, or open the contact picker\n"
        "remove:       Remove members from the current group\n"
        "promote:      Make members group admins\n"
        "demote:       Remove admin rights from members\n"
        "members:      Pick a member and manage their role\n"
        "leave -yes:   Leave the current group\n"
        "expire:       Set disappearing messages (off, 24h, 7d, 90d)\n"
        "mute:         Mute the chat for 8h, 1d, 1w or forever\n"
        "unmute:       Unmute the chat\n"
        "archive:      Archive the current chat\n"
        "unarchive:    Unarchive the current chat\n"
        "forget -yes:  Remove this chat and its media from local history only\n"
        "clear -yes:   Clear local messages but keep the chat\n"
        "send:         Send text to the current chat\n"
        "reply:        Reply to the latest incoming message\n"
        "edit:         Pick one of your text messages and edit it\n"
        "forward:      Pick a message and a destination chat\n"
        "download:     Pick stored media and download it\n"
        "pin:          Pin a message for everyone\n"
        "unpin:        Unpin a message for everyone\n"
        "info:         Show chat type, flags and group details\n"
        "export:       Write the current chat to a local text file\n"
        "delete:       Pick one of your messages and revoke it\n"
        "react:        React to a message; no emoji opens the picker\n"
        "unreact:      Remove your reaction (default: latest)\n"
        "upload:       Send a file to the current chat\n"
        "read:         Mark the current chat as read\n"
        "quit:         Stop weewassupd\n"
        "debug:        Toggle raw JSON logging\n"
        "version:      Plugin and daemon versions\n"
        "help:         This help\n"
        "\n"
        "Type in a WhatsApp chat buffer to send a message.",
        command_completion ? command_completion : "help",
        &wassup_command_cb, NULL, NULL);
    free(command_completion);
    free(command_args);

    wassup_bind_nick_click();
    weechat_hook_timer(700, 0, 1, &wassup_autoconnect_cb, NULL, NULL);
    return WEECHAT_RC_OK;
}

int
weechat_plugin_end(struct t_weechat_plugin *plugin)
{
    (void)plugin;

    wassup_unloading = 1;
    wassup_unbind_nick_click();
    wassup_picker_shutdown();
    wassup_form_shutdown();
    wassup_participants_clear();
    wassup_emoji_unload();
    weechat_key_unbind("mouse", "@chat(weewassup.*):button1");
    if (wassup_message_timer)
    {
        weechat_unhook(wassup_message_timer);
        wassup_message_timer = NULL;
    }
    if (wassup_pending_messages)
    {
        json_object_put(wassup_pending_messages);
        wassup_pending_messages = NULL;
    }
    wassup_preview_shutdown();
    if (wassup_account)
    {
        if (wassup_account->spawn_timer)
        {
            weechat_unhook(wassup_account->spawn_timer);
            wassup_account->spawn_timer = NULL;
        }
        wassup_ipc_close();
        wassup_buffers_close_all(wassup_account);
        free(wassup_account->name);
        free(wassup_account->state);
        free(wassup_account->me);
        free(wassup_account->resync_jid);
        free(wassup_account);
        wassup_account = NULL;
    }
    wassup_config_free();
    return WEECHAT_RC_OK;
}
