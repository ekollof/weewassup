#include <ctype.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#include <json-c/json.h>
#include <weechat/weechat-plugin.h>

#include "weewassup.h"
#include "wassup_emoji.h"
#include "wassup_preview.h"

static struct t_gui_buffer *wassup_chat_buffer_create(struct t_wassup_chat *chat);
static void wassup_chat_apply_visibility(struct t_wassup_chat *chat);
static void wassup_chat_stop_history(struct t_wassup_chat *chat);
static void wassup_chat_set_title(struct t_wassup_chat *chat);
static int wassup_chat_input_cb(const void *pointer, void *data,
                                struct t_gui_buffer *buffer,
                                const char *input);
static int wassup_chat_close_cb(const void *pointer, void *data,
                                struct t_gui_buffer *buffer);
static int wassup_buffer_switch_cb(const void *pointer, void *data,
                                   const char *signal, const char *type_data,
                                   void *signal_data);

static const char *
wassup_chat_display_name(struct t_wassup_chat *chat)
{
    if (!chat)
        return "";
    if (chat->name && chat->name[0])
        return chat->name;
    return chat->jid ? chat->jid : "";
}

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
wassup_sanitize_ident(char *s, size_t size)
{
    size_t i;

    if (!s || size == 0)
        return;
    for (i = 0; s[i] && i + 1 < size; i++)
    {
        unsigned char c = (unsigned char)s[i];
        if (isalnum(c) || c == '-' || c == '_' || c >= 0x80)
            continue;
        s[i] = '_';
    }
    s[i] = '\0';
    wassup_utf8_fix(s);
    if (!s[0])
        snprintf(s, size, "chat");
}

static void
wassup_sanitize_nick(char *s)
{
    if (!s)
        return;
    for (; *s; s++)
    {
        if (*s == '\t' || *s == '\n' || *s == '\r' || (unsigned char)*s < 32)
            *s = ' ';
    }
    wassup_utf8_fix(s);
}

static int
wassup_utf8_seq_len(const unsigned char *p)
{
    unsigned char c = p[0];

    if (c < 0x80)
        return 1;
    if (c >= 0xC2 && c <= 0xDF)
        return (p[1] && (p[1] & 0xC0) == 0x80) ? 2 : 0;
    if (c == 0xE0)
        return (p[1] >= 0xA0 && p[1] <= 0xBF && p[2] &&
                (p[2] & 0xC0) == 0x80)
                   ? 3 : 0;
    if ((c >= 0xE1 && c <= 0xEC) || (c >= 0xEE && c <= 0xEF))
        return (p[1] && (p[1] & 0xC0) == 0x80 && p[2] &&
                (p[2] & 0xC0) == 0x80)
                   ? 3 : 0;
    if (c == 0xED)
        return (p[1] >= 0x80 && p[1] <= 0x9F && p[2] &&
                (p[2] & 0xC0) == 0x80)
                   ? 3 : 0;
    if (c == 0xF0)
        return (p[1] >= 0x90 && p[1] <= 0xBF && p[2] && p[3] &&
                (p[2] & 0xC0) == 0x80 && (p[3] & 0xC0) == 0x80)
                   ? 4 : 0;
    if (c >= 0xF1 && c <= 0xF3)
        return (p[1] && (p[1] & 0xC0) == 0x80 && p[2] &&
                (p[2] & 0xC0) == 0x80 && p[3] &&
                (p[3] & 0xC0) == 0x80)
                   ? 4 : 0;
    if (c == 0xF4)
        return (p[1] >= 0x80 && p[1] <= 0x8F && p[2] && p[3] &&
                (p[2] & 0xC0) == 0x80 && (p[3] & 0xC0) == 0x80)
                   ? 4 : 0;
    return 0;
}

/* Replace invalid UTF-8 bytes with '?' in place. Remote WhatsApp strings are
 * supposed to be UTF-8, but never hand a malformed byte string to WeeChat. */
void
wassup_utf8_fix(char *s)
{
    unsigned char *src, *dst;

    if (!s)
        return;
    src = (unsigned char *)s;
    dst = src;
    while (*src)
    {
        int len = wassup_utf8_seq_len(src);
        if (len > 0)
        {
            if (dst != src)
                memmove(dst, src, (size_t)len);
            dst += len;
            src += len;
        }
        else
        {
            *dst++ = '?';
            src++;
        }
    }
    *dst = '\0';
}

/* Drop an incomplete multi-byte UTF-8 sequence at the end of a string.
 * snprintf byte truncation can otherwise hand invalid UTF-8 to Python
 * plugins that iterate buffers. */
void
wassup_utf8_trim(char *s)
{
    size_t len;

    if (!s)
        return;
    len = strlen(s);
    while (len > 0)
    {
        unsigned char last = (unsigned char)s[len - 1];
        size_t start, need;
        unsigned char lead;

        if ((last & 0x80) == 0)
            return;
        start = len - 1;
        while (start > 0 && ((unsigned char)s[start] & 0xC0) == 0x80)
            start--;
        lead = (unsigned char)s[start];
        if ((lead & 0xE0) == 0xC0)
            need = 2;
        else if ((lead & 0xF0) == 0xE0)
            need = 3;
        else if ((lead & 0xF8) == 0xF0)
            need = 4;
        else
        {
            s[start] = '\0';
            return;
        }
        if (len - start >= need)
            return;
        s[start] = '\0';
        len = start;
    }
}

static struct t_wassup_chat *
wassup_chat_alloc(struct t_wassup_account *account, const char *jid,
                  const char *name, const char *kind)
{
    struct t_wassup_chat *chat;

    chat = calloc(1, sizeof(*chat));
    if (!chat)
        return NULL;
    chat->jid = strdup(jid ? jid : "");
    chat->name = strdup(name ? name : "");
    chat->kind = strdup((kind && kind[0]) ? kind : "dm");
    if (!chat->jid || !chat->name || !chat->kind)
    {
        free(chat->jid);
        free(chat->name);
        free(chat->kind);
        free(chat);
        return NULL;
    }
    chat->account = account;
    chat->online = -1;
    chat->next_chat = account->chats;
    if (account->chats)
        account->chats->prev_chat = chat;
    account->chats = chat;
    return chat;
}

struct t_wassup_chat *
wassup_chat_search(struct t_wassup_account *account, const char *jid)
{
    struct t_wassup_chat *chat;

    if (!account || !jid)
        return NULL;
    for (chat = account->chats; chat; chat = chat->next_chat)
    {
        if (chat->jid && strcmp(chat->jid, jid) == 0)
            return chat;
    }
    return NULL;
}

struct t_wassup_chat *
wassup_chat_ensure(struct t_wassup_account *account, const char *jid,
                   const char *name, const char *kind, int create_buffer)
{
    struct t_wassup_chat *chat;

    if (!account || !jid || !jid[0])
        return NULL;
    chat = wassup_chat_search(account, jid);
    if (!chat)
        chat = wassup_chat_alloc(account, jid, name, kind);
    if (!chat)
        return NULL;
    if (name && name[0] && (!chat->name || strcmp(chat->name, name) != 0))
    {
        char *copy = strdup(name);
        if (copy)
        {
            wassup_utf8_fix(copy);
            free(chat->name);
            chat->name = copy;
        }
    }
    if (kind && kind[0] && (!chat->kind || strcmp(chat->kind, kind) != 0))
    {
        char *copy = strdup(kind);
        if (copy)
        {
            free(chat->kind);
            chat->kind = copy;
        }
    }
    if (create_buffer && !chat->buffer)
        wassup_chat_buffer_create(chat);
    return chat;
}

static int
wassup_buffer_name_taken(const char *name)
{
    char full[256];

    snprintf(full, sizeof(full), "%s.%s", WEEWASSUP_PLUGIN_NAME, name);
    return weechat_buffer_search("==", full) != NULL;
}

static struct t_gui_buffer *
wassup_chat_buffer_create(struct t_wassup_chat *chat)
{
    char slug[96];
    char name[192];
    char full[256];
    char short_name[96];
    char completion[2048];
    struct t_config_option *completion_option;
    const char *completion_base;
    int suffix = 1;
    struct t_gui_buffer *buffer;

    if (!chat || chat->buffer)
        return chat ? chat->buffer : NULL;

    snprintf(slug, sizeof(slug), "%s", wassup_chat_display_name(chat));
    wassup_sanitize_ident(slug, sizeof(slug));
    wassup_utf8_trim(slug);
    snprintf(name, sizeof(name), "default.%s", slug);
    while (wassup_buffer_name_taken(name) && suffix < 1000)
    {
        suffix++;
        snprintf(name, sizeof(name), "default.%s-%d", slug, suffix);
    }

    buffer = weechat_buffer_new(name,
                                &wassup_chat_input_cb, chat, NULL,
                                &wassup_chat_close_cb, chat, NULL);
    if (!buffer)
    {
        wassup_error("failed to create buffer %s", name);
        return NULL;
    }

    snprintf(full, sizeof(full), "%s.%s", WEEWASSUP_PLUGIN_NAME, name);
    snprintf(short_name, sizeof(short_name), "%s", wassup_chat_display_name(chat));
    if (strlen(short_name) > 32)
        short_name[32] = '\0';
    wassup_utf8_trim(short_name);

    weechat_buffer_set(buffer, "localvar_set_type",
                       (chat->kind && (strcmp(chat->kind, "group") == 0 ||
                                       strcmp(chat->kind, "channel") == 0))
                           ? "channel" : "private");
    weechat_buffer_set(buffer, "localvar_set_server", "default");
    weechat_buffer_set(buffer, "localvar_set_channel",
                       wassup_chat_display_name(chat));
    weechat_buffer_set(buffer, "localvar_set_wassup_jid", chat->jid);
    weechat_buffer_set(buffer, "localvar_set_wassup_kind",
                       chat->kind ? chat->kind : "dm");
    weechat_buffer_set(buffer, "localvar_set_wassup_account", "default");
    completion_option = weechat_config_get("weechat.completion.default_template");
    completion_base = completion_option
                          ? weechat_config_string(completion_option)
                          : NULL;
    if (completion_base && strstr(completion_base, "%(wassup_emojis)"))
        snprintf(completion, sizeof(completion), "%s", completion_base);
    else if (completion_base && completion_base[0])
        snprintf(completion, sizeof(completion), "%s|%%(wassup_emojis)",
                 completion_base);
    else
        snprintf(completion, sizeof(completion), "%%(wassup_emojis)");
    weechat_buffer_set(buffer, "localvar_set_completion_default_template",
                       completion);
    weechat_buffer_set(buffer, "short_name", short_name);
    weechat_buffer_set(buffer, "title", wassup_chat_display_name(chat));
    weechat_buffer_set(buffer, "nicklist", "0");
    if (chat->reply_to_id)
        weechat_buffer_set(buffer, "input_prompt", "[reply]");
    else if (chat->edit_id)
        weechat_buffer_set(buffer, "input_prompt", "[edit]");

    chat->buffer = buffer;
    wassup_chat_apply_visibility(chat);
    return buffer;
}

static void
wassup_chat_set_title(struct t_wassup_chat *chat)
{
    char title[192];
    const char *presence;

    if (!chat || !chat->buffer)
        return;
    presence = (chat->presence && chat->presence[0]) ? chat->presence : NULL;
    if (chat->unread > 0 && presence)
        snprintf(title, sizeof(title), "%s (%d new) - %s",
                 wassup_chat_display_name(chat), chat->unread, presence);
    else if (chat->unread > 0)
        snprintf(title, sizeof(title), "%s (%d new)",
                 wassup_chat_display_name(chat), chat->unread);
    else if (presence)
        snprintf(title, sizeof(title), "%s - %s",
                 wassup_chat_display_name(chat), presence);
    else
        snprintf(title, sizeof(title), "%s", wassup_chat_display_name(chat));
    wassup_utf8_trim(title);
    weechat_buffer_set(chat->buffer, "title", title);
}

void
wassup_chat_set_typing(struct t_wassup_chat *chat, const char *nick,
                       const char *state)
{
    char clean[128];
    char signal_data[192];

    if (!chat || !chat->buffer || !state)
        return;
    snprintf(clean, sizeof(clean), "%s", (nick && nick[0]) ? nick : "unknown");
    wassup_sanitize_nick(clean);
    wassup_utf8_trim(clean);
    /* The typing plugin parses the buffer pointer as hex without "0x". */
    snprintf(signal_data, sizeof(signal_data), "%lx;%s;%s",
             (unsigned long)(void *)chat->buffer, state, clean);
    weechat_hook_signal_send("typing_set_nick", WEECHAT_HOOK_SIGNAL_STRING,
                             signal_data);
}

void
wassup_chat_reset_typing(struct t_wassup_chat *chat)
{
    if (chat && chat->buffer)
        weechat_hook_signal_send("typing_reset_buffer",
                                 WEECHAT_HOOK_SIGNAL_POINTER, chat->buffer);
}

void
wassup_chat_request_presence(struct t_wassup_chat *chat)
{
    struct json_object *request;

    if (!chat || !chat->jid || !chat->kind || strcmp(chat->kind, "dm") != 0)
        return;
    if (!chat->account || !chat->account->state ||
        strcmp(chat->account->state, "connected") != 0)
        return;
    request = wassup_request_new(chat->account, "presence");
    if (!request)
        return;
    json_object_object_add(request, "chat", json_object_new_string(chat->jid));
    wassup_request_send(chat->account, request);
}

void
wassup_chat_set_presence(struct t_wassup_chat *chat, const char *text)
{
    char *copy = NULL;

    if (!chat)
        return;
    if (text && text[0])
    {
        copy = strdup(text);
        if (copy)
        {
            wassup_utf8_fix(copy);
            wassup_utf8_trim(copy);
        }
    }
    free(chat->presence);
    chat->presence = copy;
    wassup_chat_set_title(chat);
}

void
wassup_chats_clear_presence(struct t_wassup_account *account)
{
    struct t_wassup_chat *chat;

    if (!account)
        return;
    for (chat = account->chats; chat; chat = chat->next_chat)
    {
        wassup_chat_set_presence(chat, NULL);
        chat->online = -1;
        chat->last_seen = 0;
    }
    wassup_server_nicklist_refresh(account);
}

void
wassup_chat_forget(struct t_wassup_account *account, const char *jid)
{
    struct t_wassup_chat *chat;

    if (!account || !jid)
        return;
    chat = wassup_chat_search(account, jid);
    if (!chat)
        return;
    wassup_chat_clear_reply_target(chat);
    wassup_chat_clear_edit_target(chat);
    if (chat->buffer)
    {
        wassup_chat_reset_typing(chat);
        weechat_buffer_close(chat->buffer);
        chat->buffer = NULL;
    }
    wassup_chat_stop_history(chat);
    if (chat->prev_chat)
        chat->prev_chat->next_chat = chat->next_chat;
    else
        account->chats = chat->next_chat;
    if (chat->next_chat)
        chat->next_chat->prev_chat = chat->prev_chat;
    wassup_server_nicklist_refresh(account);
    free(chat->jid);
    free(chat->name);
    free(chat->kind);
    free(chat->last_in_id);
    free(chat->last_in_sender);
    free(chat->presence);
    free(chat);
}

void
wassup_chat_clear(struct t_wassup_chat *chat)
{
    if (!chat)
        return;
    wassup_chat_clear_reply_target(chat);
    wassup_chat_clear_edit_target(chat);
    wassup_chat_stop_history(chat);
    chat->history_loaded = 0;
    chat->history_pending = 0;
    chat->needs_sync = 0;
    chat->resync_sent = 0;
    chat->unread = 0;
    chat->last_ts = 0;
    chat->last_in_ts = 0;
    free(chat->last_in_id);
    chat->last_in_id = NULL;
    free(chat->last_in_sender);
    chat->last_in_sender = NULL;
    if (chat->buffer)
    {
        weechat_buffer_clear(chat->buffer);
        wassup_chat_set_title(chat);
        if (weechat_current_buffer() == chat->buffer)
            wassup_chat_request_history(chat, 0);
    }
}

void
wassup_chat_update(struct t_wassup_account *account, const char *jid,
                   const char *name, const char *kind, int unread,
                   long long last_ts)
{
    struct t_wassup_chat *chat;

    chat = wassup_chat_ensure(account, jid, name, kind, 0);
    if (!chat)
        return;
    if (unread >= 0)
        chat->unread = unread;
    if (last_ts > chat->last_ts)
        chat->last_ts = last_ts;
    wassup_chat_set_title(chat);
    wassup_chat_apply_visibility(chat);
}

int
wassup_chat_resync(struct t_wassup_chat *chat, int count)
{
    struct json_object *request;

    if (!chat || !chat->account || !chat->account->state ||
        strcmp(chat->account->state, "connected") != 0)
        return -1;
    if (!wassup_ipc_is_connected() || chat->account->resync_jid)
        return -1;
    if (count <= 0 || count > 200)
        count = 50;

    request = wassup_request_new(chat->account, "resync");
    if (!request)
        return -1;
    chat->account->resync_jid = strdup(chat->jid);
    if (!chat->account->resync_jid)
    {
        json_object_put(request);
        return -1;
    }
    chat->resync_sent = 1;

    json_object_object_add(request, "chat", json_object_new_string(chat->jid));
    json_object_object_add(request, "limit", json_object_new_int(count));
    if (wassup_request_send(chat->account, request) != 0)
    {
        free(chat->account->resync_jid);
        chat->account->resync_jid = NULL;
        chat->resync_sent = 0;
        return -1;
    }
    return 0;
}

void
wassup_chat_send_text(struct t_wassup_chat *chat, const char *text)
{
    struct json_object *request;
    char *expanded;

    if (!chat || !text || !text[0])
        return;
    if (!chat->account || !chat->account->state ||
        strcmp(chat->account->state, "connected") != 0)
    {
        wassup_error("not connected to WhatsApp");
        return;
    }
    expanded = wassup_emoji_replace(text);
    request = wassup_request_new(chat->account, "send");
    if (!request)
    {
        free(expanded);
        return;
    }
    json_object_object_add(request, "chat", json_object_new_string(chat->jid));
    json_object_object_add(request, "text",
                           json_object_new_string(expanded ? expanded : text));
    if (wassup_request_send(chat->account, request) != 0)
        wassup_error("failed to send message");
    free(expanded);
}

void
wassup_chat_clear_reply_target(struct t_wassup_chat *chat)
{
    if (!chat)
        return;
    free(chat->reply_to_id);
    chat->reply_to_id = NULL;
    free(chat->reply_to_sender);
    chat->reply_to_sender = NULL;
    if (chat->buffer)
        weechat_buffer_set(chat->buffer, "input_prompt",
                           chat->edit_id ? "[edit]" : "");
}

void
wassup_chat_set_reply_target(struct t_wassup_chat *chat, const char *id,
                             const char *sender)
{
    if (!chat || !id || !id[0])
        return;
    wassup_chat_clear_edit_target(chat);
    wassup_chat_clear_reply_target(chat);
    chat->reply_to_id = strdup(id);
    chat->reply_to_sender = (sender && sender[0]) ? strdup(sender) : NULL;
    if (chat->buffer)
        weechat_buffer_set(chat->buffer, "input_prompt", "[reply]");
}

void
wassup_chat_clear_edit_target(struct t_wassup_chat *chat)
{
    if (!chat)
        return;
    free(chat->edit_id);
    chat->edit_id = NULL;
    if (chat->buffer)
        weechat_buffer_set(chat->buffer, "input_prompt",
                           chat->reply_to_id ? "[reply]" : "");
}

void
wassup_chat_set_edit_target(struct t_wassup_chat *chat, const char *id)
{
    if (!chat || !id || !id[0])
        return;
    wassup_chat_clear_reply_target(chat);
    wassup_chat_clear_edit_target(chat);
    chat->edit_id = strdup(id);
    if (chat->buffer)
        weechat_buffer_set(chat->buffer, "input_prompt", "[edit]");
}

void
wassup_chat_send_edit(struct t_wassup_chat *chat, const char *text)
{
    struct json_object *request;
    char *expanded;

    if (!chat || !chat->edit_id || !text || !text[0])
        return;
    if (!chat->account || !chat->account->state ||
        strcmp(chat->account->state, "connected") != 0)
    {
        wassup_error("not connected to WhatsApp");
        return;
    }
    expanded = wassup_emoji_replace(text);
    request = wassup_request_new(chat->account, "edit");
    if (!request)
    {
        free(expanded);
        return;
    }
    json_object_object_add(request, "chat", json_object_new_string(chat->jid));
    json_object_object_add(request, "text",
                           json_object_new_string(expanded ? expanded : text));
    json_object_object_add(request, "message_id",
                           json_object_new_string(chat->edit_id));
    if (wassup_request_send(chat->account, request) != 0)
        wassup_error("failed to edit message");
    wassup_chat_clear_edit_target(chat);
    free(expanded);
}

void
wassup_chat_send_reply(struct t_wassup_chat *chat, const char *text)
{
    struct json_object *request;
    char *expanded;

    if (!chat || !chat->reply_to_id || !text || !text[0])
        return;
    if (!chat->account || !chat->account->state ||
        strcmp(chat->account->state, "connected") != 0)
    {
        wassup_error("not connected to WhatsApp");
        return;
    }
    expanded = wassup_emoji_replace(text);
    request = wassup_request_new(chat->account, "reply");
    if (!request)
    {
        free(expanded);
        return;
    }
    json_object_object_add(request, "chat", json_object_new_string(chat->jid));
    json_object_object_add(request, "text",
                           json_object_new_string(expanded ? expanded : text));
    json_object_object_add(request, "message_id",
                           json_object_new_string(chat->reply_to_id));
    if (chat->reply_to_sender && chat->reply_to_sender[0])
        json_object_object_add(request, "sender",
                               json_object_new_string(chat->reply_to_sender));
    if (wassup_request_send(chat->account, request) != 0)
        wassup_error("failed to send reply");
    wassup_chat_clear_reply_target(chat);
    free(expanded);
}

void
wassup_chat_request_history(struct t_wassup_chat *chat, int limit)
{
    struct json_object *request;
    int count;

    if (!chat || chat->history_pending)
        return;
    if (limit > 0)
        count = limit;
    else if (chat->history_limit > 0)
        count = chat->history_limit;
    else
        count = weechat_config_integer(wassup_config.look_history_count);
    if (count <= 0)
        count = 100;
    if (count > 1000)
        count = 1000;
    request = wassup_request_new(chat->account, "history");
    if (!request)
        return;
    json_object_object_add(request, "chat", json_object_new_string(chat->jid));
    json_object_object_add(request, "limit", json_object_new_int(count));
    chat->history_pending = 1;
    if (wassup_request_send(chat->account, request) != 0)
        chat->history_pending = 0;
}

void
wassup_chat_send_read(struct t_wassup_chat *chat)
{
    struct json_object *request;

    if (!chat || !chat->last_in_id || !chat->last_in_id[0] ||
        chat->last_in_ts <= 0)
        return;
    if (chat->kind && strcmp(chat->kind, "channel") == 0)
    {
        if (chat->unread > 0)
        {
            chat->unread = 0;
            wassup_chat_set_title(chat);
        }
        return;
    }
    if (!weechat_config_boolean(wassup_config.look_read_on_focus))
        return;
    if (!chat->account || !chat->account->state ||
        strcmp(chat->account->state, "connected") != 0)
        return;

    request = wassup_request_new(chat->account, "read");
    if (!request)
        return;
    json_object_object_add(request, "chat", json_object_new_string(chat->jid));
    json_object_object_add(request, "message_id",
                           json_object_new_string(chat->last_in_id));
    if (chat->last_in_sender && chat->last_in_sender[0])
        json_object_object_add(request, "sender",
                               json_object_new_string(chat->last_in_sender));
    json_object_object_add(request, "ts",
                           json_object_new_int64((int64_t)chat->last_in_ts));
    if (wassup_request_send(chat->account, request) != 0)
        return;
    chat->unread = 0;
    wassup_chat_set_title(chat);
}

static const char *
wassup_color_option(struct t_config_option *option, const char *fallback)
{
    const char *value = option ? weechat_config_string(option) : NULL;

    if (!value || !value[0])
        value = fallback;
    return weechat_color(value);
}

/* WhatsApp text is remote input: never let it smuggle WeeChat color codes or
 * line breaks that could forge a prefix. */
static char *
wassup_clean_text(const char *text)
{
    size_t len, i;
    char *out;

    if (!text)
        return NULL;
    len = strlen(text);
    out = malloc(len + 1);
    if (!out)
        return NULL;
    for (i = 0; i < len; i++)
    {
        unsigned char c = (unsigned char)text[i];
        if (c < 32 || c == 127)
            out[i] = ' ';
        else
            out[i] = text[i];
    }
    out[len] = '\0';
    wassup_utf8_fix(out);
    return out;
}

#define WASSUP_MESSAGE_TAG "wassup_msg_"

static int
wassup_message_tag(char *tag, size_t size, const char *id)
{
    int n;

    if (!id || !id[0] ||
        strspn(id, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz_-.:") != strlen(id))
        return 0;
    n = snprintf(tag, size, "%s%s", WASSUP_MESSAGE_TAG, id);
    return n > 0 && (size_t)n < size;
}

static char *
wassup_message_body(const char *text, const char *reactions)
{
    char *body = wassup_clean_text(text);
    char *suffix, *combined;
    size_t size;

    if (!body || !reactions || !reactions[0])
        return body;
    suffix = wassup_clean_text(reactions);
    if (!suffix)
        return body;
    size = strlen(body) + strlen(suffix) + sizeof(" []");
    combined = malloc(size);
    if (combined)
    {
        snprintf(combined, size, "%s [%s]", body, suffix);
        free(body);
        body = combined;
    }
    free(suffix);
    return body;
}

void
wassup_chat_update_reactions(struct t_wassup_chat *chat, const char *id,
                             const char *text, const char *reactions)
{
    struct t_hdata *hbuf, *hlines, *hline, *hdata;
    struct t_hashtable *update;
    void *lines, *line;
    char tag[160];
    char *body;
    size_t i;

    if (!chat || !chat->buffer || !text || !wassup_message_tag(tag, sizeof(tag), id))
        return;
    if (chat->history_messages)
        for (i = chat->history_index;
             i < json_object_array_length(chat->history_messages); i++)
        {
            struct json_object *msg = json_object_array_get_idx(chat->history_messages, i);
            const char *pending_id = wassup_jstr(msg, "id");

            if (pending_id && strcmp(pending_id, id) == 0)
                json_object_object_add(msg, "reactions",
                                       json_object_new_string(reactions ? reactions : ""));
        }
    hbuf = weechat_hdata_get("buffer");
    hlines = weechat_hdata_get("lines");
    hline = weechat_hdata_get("line");
    hdata = weechat_hdata_get("line_data");
    lines = weechat_hdata_pointer(hbuf, chat->buffer, "own_lines");
    if (!lines)
        return;
    body = wassup_message_body(text, reactions);
    if (!body)
        return;
    update = weechat_hashtable_new(1, WEECHAT_HASHTABLE_STRING,
                                   WEECHAT_HASHTABLE_STRING, NULL, NULL);
    if (update)
    {
        weechat_hashtable_set(update, "message", body);
        for (line = weechat_hdata_pointer(hlines, lines, "last_line"); line;
             line = weechat_hdata_pointer(hline, line, "prev_line"))
        {
            void *data = weechat_hdata_pointer(hline, line, "data");
            int j, count;

            if (!data)
                continue;
            count = weechat_hdata_integer(hdata, data, "tags_count");
            for (j = 0; j < count; j++)
            {
                char key[32];
                const char *value;

                snprintf(key, sizeof(key), "%d|tags_array", j);
                value = weechat_hdata_string(hdata, data, key);
                if (value && strcmp(value, tag) == 0)
                {
                    weechat_hdata_update(hdata, data, update);
                    break;
                }
            }
        }
        weechat_hashtable_free(update);
    }
    free(body);
}

void
wassup_chat_update_status(struct t_wassup_chat *chat, const char *id,
                          int status)
{
    struct t_hdata *hbuf, *hlines, *hline, *hdata;
    struct t_hashtable *update;
    void *lines, *line;
    char tag[160];
    const char *prefix = status >= 1 ? "me ✓✓" : "me ✓";

    if (!chat || !chat->buffer || !wassup_message_tag(tag, sizeof(tag), id))
        return;
    hbuf = weechat_hdata_get("buffer");
    hlines = weechat_hdata_get("lines");
    hline = weechat_hdata_get("line");
    hdata = weechat_hdata_get("line_data");
    if (!hbuf || !hlines || !hline || !hdata)
        return;
    lines = weechat_hdata_pointer(hbuf, chat->buffer, "own_lines");
    if (!lines)
        return;
    update = weechat_hashtable_new(1, WEECHAT_HASHTABLE_STRING,
                                   WEECHAT_HASHTABLE_STRING, NULL, NULL);
    if (!update)
        return;
    weechat_hashtable_set(update, "prefix", prefix);
    for (line = weechat_hdata_pointer(hlines, lines, "last_line"); line;
         line = weechat_hdata_pointer(hline, line, "prev_line"))
    {
        void *data = weechat_hdata_pointer(hline, line, "data");
        int j, count;

        if (!data)
            continue;
        count = weechat_hdata_integer(hdata, data, "tags_count");
        for (j = 0; j < count; j++)
        {
            char key[32];
            const char *value;

            snprintf(key, sizeof(key), "%d|tags_array", j);
            value = weechat_hdata_string(hdata, data, key);
            if (value && strcmp(value, tag) == 0)
            {
                weechat_hdata_update(hdata, data, update);
                break;
            }
        }
    }
    weechat_hashtable_free(update);
}

void
wassup_chat_print(struct t_wassup_chat *chat, long long ts, int from_me,
                  const char *sender_name, const char *text, const char *id,
                  const char *reactions, int history, int mentions_me,
                  int status)
{
    char nick[128];
    char tags[256];
    char message_tag[160];
    char *clean;
    const char *body;
    const char *color;
    const char *reset;
    int focused;
    int is_system;

    if (!chat || !text)
        return;
    if (!chat->buffer)
        wassup_chat_buffer_create(chat);
    if (!chat->buffer)
        return;
    if (!history)
        weechat_buffer_set(chat->buffer, "hidden", "0");

    if (from_me)
        snprintf(nick, sizeof(nick), "%s", status >= 1 ? "me ✓✓" : "me ✓");
    else
        snprintf(nick, sizeof(nick), "%s",
                 (sender_name && sender_name[0]) ? sender_name : "unknown");
    wassup_sanitize_nick(nick);
    wassup_utf8_trim(nick);

    if (from_me)
        color = wassup_color_option(wassup_config.look_color_self, "green");
    else
        color = wassup_color_option(wassup_config.look_color_nick, "cyan");
    is_system = !from_me && sender_name && strcmp(sender_name, "system") == 0;
    if (is_system)
        color = weechat_color("darkgray");
    reset = weechat_color("reset");

    tags[0] = '\0';
    if (history)
    {
        snprintf(tags, sizeof(tags),
                 "no_highlight,no_notify,logger_backlog,wassup_history");
    }
    else if (is_system)
    {
        snprintf(tags, sizeof(tags), "no_highlight,no_notify,wassup_system");
    }
    else if (from_me)
    {
        snprintf(tags, sizeof(tags), "self_msg,no_highlight,no_notify");
    }
    else if (weechat_config_string(wassup_config.look_notify_policy) &&
             strcmp(weechat_config_string(wassup_config.look_notify_policy),
                    "off") == 0)
    {
        snprintf(tags, sizeof(tags),
                 "no_highlight,no_notify%s",
                 mentions_me ? ",wassup_mention" : "");
    }
    else if (weechat_config_string(wassup_config.look_notify_policy) &&
             strcmp(weechat_config_string(wassup_config.look_notify_policy),
                    "mentions") == 0 &&
             !mentions_me)
    {
        snprintf(tags, sizeof(tags), "no_highlight,no_notify");
    }
    else if (mentions_me && chat->muted)
    {
        snprintf(tags, sizeof(tags),
                 "notify_highlight,no_notify,wassup_mention");
    }
    else if (mentions_me)
    {
        snprintf(tags, sizeof(tags),
                 "notify_message,notify_highlight,wassup_mention");
    }
    else if (chat->muted)
    {
        snprintf(tags, sizeof(tags), "no_highlight,no_notify");
    }
    else
    {
        snprintf(tags, sizeof(tags), "notify_message,no_highlight");
    }
    if (wassup_message_tag(message_tag, sizeof(message_tag), id))
    {
        size_t used = strlen(tags);
        snprintf(tags + used, sizeof(tags) - used, ",%s", message_tag);
    }

    if (ts <= 0)
        ts = (long long)time(NULL);

    clean = wassup_message_body(text, reactions);
    body = clean ? clean : text;
    weechat_printf_date_tags(chat->buffer, (time_t)ts, tags,
                             "%s%s%s\t%s", color, nick, reset, body);
    free(clean);

    if (ts > chat->last_ts)
        chat->last_ts = ts;

    if (!from_me && !history)
    {
        chat->last_in_ts = ts;
        focused = (weechat_current_buffer() == chat->buffer);
        if (!focused)
        {
            chat->unread++;
            wassup_chat_set_title(chat);
        }
    }
}

void
wassup_chat_print_media(struct t_wassup_chat *chat, const char *path,
                        const char *mime, const char *name, long long size){
    const char *base;
    char base_buf[512];
    char size_text[32];
    char *tag;
    char *tags;
    size_t tags_len;

    if (!chat || !chat->buffer || !path || !path[0])
        return;
    if (name && name[0])
    {
        base = name;
    }
    else
    {
        base = strrchr(path, '/');
        base = base ? base + 1 : path;
    }
    snprintf(base_buf, sizeof(base_buf), "%s", base);
    wassup_utf8_fix(base_buf);
    wassup_utf8_trim(base_buf);
    base = base_buf;
    if (size >= 1024 * 1024)
        snprintf(size_text, sizeof(size_text), "%.1f MiB",
                 (double)size / (1024.0 * 1024.0));
    else
        snprintf(size_text, sizeof(size_text), "%lld KiB",
                 (size + 1023) / 1024);

    tag = wassup_file_tag(path);
    tags_len = (tag ? strlen(tag) : 0) + 64;
    tags = malloc(tags_len);
    if (tags)
    {
        snprintf(tags, tags_len, "no_highlight,no_notify%s%s",
                 tag ? "," : "", tag ? tag : "");
        weechat_printf_date_tags(chat->buffer, 0, tags,
                                 "%s[file] %s (%s)%s",
                                 wassup_color_option(wassup_config.look_color_system,
                                                     "darkgray"),
                                 base, size_text, weechat_color("reset"));
        free(tags);
    }
    free(tag);

    wassup_preview_local_file(chat->buffer, path, mime);
}

static char *
wassup_replace_all(const char *src, const char *from, const char *to)
{
    size_t from_len = strlen(from);
    size_t to_len = strlen(to);
    size_t count = 0;
    const char *p = src;
    size_t out_len;
    char *out, *q;

    if (from_len == 0)
        return NULL;
    while ((p = strstr(p, from)) != NULL)
    {
        count++;
        p += from_len;
    }
    if (count == 0)
        return NULL;
    if (to_len >= from_len)
        out_len = strlen(src) + count * (to_len - from_len) + 1;
    else
        out_len = strlen(src) - count * (from_len - to_len) + 1;
    out = malloc(out_len);
    if (!out)
        return NULL;
    q = out;
    p = src;
    for (;;)
    {
        const char *hit = strstr(p, from);
        size_t chunk;
        if (!hit)
        {
            snprintf(q, out_len - (size_t)(q - out), "%s", p);
            break;
        }
        chunk = (size_t)(hit - p);
        memcpy(q, p, chunk);
        q += chunk;
        memcpy(q, to, to_len);
        q += to_len;
        p = hit + from_len;
    }
    return out;
}

/* Rewrite existing message prefixes when a LID sender gets a real name. */
void
wassup_chat_rename_sender(const char *jid, const char *name)
{
    char from[128];
    char clean[128];
    const char *at;
    struct t_wassup_chat *chat;
    struct t_hdata *hbuf, *hlines, *hline, *hdata;
    struct t_hashtable *update;

    if (!wassup_account || !jid || !jid[0] || !name || !name[0])
        return;
    at = strchr(jid, '@');
    if (!at || (size_t)(at - jid) >= sizeof(from))
        return;
    memcpy(from, jid, (size_t)(at - jid));
    from[at - jid] = '\0';
    if (!from[0] || strcmp(from, name) == 0)
        return;

    snprintf(clean, sizeof(clean), "%s", name);
    wassup_sanitize_nick(clean);
    wassup_utf8_trim(clean);
    if (!clean[0])
        return;

    hbuf = weechat_hdata_get("buffer");
    hlines = weechat_hdata_get("lines");
    hline = weechat_hdata_get("line");
    hdata = weechat_hdata_get("line_data");
    if (!hbuf || !hlines || !hline || !hdata)
        return;

    update = weechat_hashtable_new(8, WEECHAT_HASHTABLE_STRING,
                                   WEECHAT_HASHTABLE_STRING, NULL, NULL);
    if (!update)
        return;

    for (chat = wassup_account->chats; chat; chat = chat->next_chat)
    {
        void *own_lines, *line;

        if (!chat->buffer)
            continue;
        own_lines = weechat_hdata_pointer(hbuf, chat->buffer, "own_lines");
        if (!own_lines)
            continue;
        line = weechat_hdata_pointer(hlines, own_lines, "last_line");
        while (line)
        {
            void *line_data = weechat_hdata_pointer(hline, line, "data");
            const char *prefix =
                line_data ? weechat_hdata_string(hdata, line_data, "prefix")
                          : NULL;

            if (prefix && strstr(prefix, from))
            {
                char *replaced = wassup_replace_all(prefix, from, clean);
                if (replaced)
                {
                    weechat_hashtable_set(update, "prefix", replaced);
                    weechat_hdata_update(hdata, line_data, update);
                    free(replaced);
                }
            }
            line = weechat_hdata_pointer(hline, line, "prev_line");
        }
    }
    weechat_hashtable_free(update);
}

static void
wassup_chat_stop_history(struct t_wassup_chat *chat)
{
    if (chat->history_timer)
        weechat_unhook(chat->history_timer);
    chat->history_timer = NULL;
    if (chat->history_messages)
        json_object_put(chat->history_messages);
    chat->history_messages = NULL;
}

void
wassup_chat_reload(struct t_wassup_chat *chat)
{
    if (!chat)
        return;
    wassup_chat_stop_history(chat);
    chat->history_loaded = 0;
    chat->history_pending = 0;
    if (chat->buffer && weechat_current_buffer() == chat->buffer)
    {
        weechat_buffer_clear(chat->buffer);
        wassup_chat_request_history(chat, 0);
    }
}

void
wassup_chat_reload_limit(struct t_wassup_chat *chat, int count)
{
    if (!chat)
        return;
    if (count <= 0)
        count = weechat_config_integer(wassup_config.look_history_count);
    if (count <= 0)
        count = 100;
    if (count > 1000)
        count = 1000;
    chat->history_limit = count;
    wassup_chat_stop_history(chat);
    chat->history_loaded = 0;
    chat->history_pending = 0;
    if (chat->buffer)
    {
        weechat_buffer_clear(chat->buffer);
        wassup_chat_request_history(chat, count);
    }
}

static int
wassup_chat_history_tick(const void *pointer, void *data, int remaining_calls)
{
    struct t_wassup_chat *chat = (struct t_wassup_chat *)pointer;
    struct json_object *messages = chat->history_messages;
    size_t size = json_object_array_length(messages);
    int count;

    (void)data;
    (void)remaining_calls;
    if (chat->history_timer && wassup_preview_pending(chat->buffer))
        return WEECHAT_RC_OK;
    while (chat->history_index < size)
    {
        struct json_object *m = json_object_array_get_idx(messages,
                                                         chat->history_index++);
        const char *text = wassup_jstr(m, "text");
        const char *sender_name = wassup_jstr(m, "sender_name");
        const char *id = wassup_jstr(m, "id");
        const char *sender = wassup_jstr(m, "sender");
        const char *media_path = wassup_jstr(m, "media_path");
        const char *media_mime = wassup_jstr(m, "media_mime");
        const char *media_name = wassup_jstr(m, "media_name");
        long long media_size = wassup_jll(m, "media_size", 0);
        long long ts = wassup_jll(m, "ts", 0);
        int from_me = wassup_jbool(m, "from_me");
        int mentions_me = wassup_jbool(m, "mentions_me");

        if (!text || !text[0])
            continue;
        wassup_chat_print(chat, ts, from_me, sender_name, text, id,
                          wassup_jstr(m, "reactions"), 1, mentions_me,
                          (int)wassup_jll(m, "status", 0));
        if (media_path && media_path[0])
            wassup_chat_print_media(chat, media_path, media_mime, media_name,
                                    media_size);
        if (!from_me && id && ts >= chat->last_in_ts &&
            !(sender_name && strcmp(sender_name, "system") == 0))
        {
            free(chat->last_in_id);
            chat->last_in_id = strdup(id);
            free(chat->last_in_sender);
            chat->last_in_sender = sender ? strdup(sender) : NULL;
            chat->last_in_ts = ts;
            chat->history_loaded = 1;
        }
        chat->history_printed++;
        if (media_path && media_path[0] && wassup_preview_pending(chat->buffer))
        {
            if (!chat->history_timer)
                chat->history_timer = weechat_hook_timer(
                    50, 0, 0, &wassup_chat_history_tick, chat, NULL);
            if (chat->history_timer)
                return WEECHAT_RC_OK;
        }
    }
    count = chat->history_printed;

    /* Ask the daemon to fetch previewable media this history window is
     * still missing; previews arrive as media events after the marker. */
    int missing_media = 0;
    if (weechat_config_boolean(wassup_config.look_icat_enabled)
        && weechat_config_boolean(wassup_config.look_icat_history_media))
    {
        size_t i;

        for (i = 0; i < size; i++)
        {
            struct json_object *m = json_object_array_get_idx(messages, i);
            const char *kind = wassup_jstr(m, "media_kind");
            const char *path = wassup_jstr(m, "media_path");

            if (kind && (!strcmp(kind, "image") || !strcmp(kind, "video") ||
                         !strcmp(kind, "document"))
                && !(path && path[0]))
                missing_media++;
        }
    }

    wassup_chat_stop_history(chat);
    if (chat->buffer)
        weechat_printf_date_tags(chat->buffer, 0,
                                 "no_highlight,no_notify,logger_backlog",
                                 "%s-- %d message%s from local history --",
                                 weechat_color("darkgray"), count,
                                 count == 1 ? "" : "s");
    if (missing_media > 0 && chat->jid && chat->jid[0])
    {
        struct json_object *request =
            wassup_request_new(chat->account, "downloadmedia");

        if (request)
        {
            json_object_object_add(request, "chat",
                                   json_object_new_string(chat->jid));
            json_object_object_add(request, "limit",
                                   json_object_new_int(missing_media > 20
                                                           ? 20
                                                           : missing_media));
            wassup_request_send(chat->account, request);
        }
    }
    if (chat->buffer && weechat_current_buffer() == chat->buffer)
        wassup_chat_send_read(chat);
    return WEECHAT_RC_OK;
}

void
wassup_chat_print_history(struct t_wassup_chat *chat,
                          struct json_object *messages)
{
    if (!chat)
        return;
    wassup_chat_stop_history(chat);
    chat->history_pending = 0;
    chat->history_loaded = 1;
    if (!chat->buffer)
        return;
    if (!messages || !json_object_is_type(messages, json_type_array))
    {
        weechat_printf(chat->buffer, "%sno local history for %s",
                       weechat_prefix("network"),
                       wassup_chat_display_name(chat));
        return;
    }
    chat->history_messages = json_object_get(messages);
    chat->history_index = 0;
    chat->history_printed = 0;
    wassup_chat_history_tick(chat, NULL, 0);
}

static int
wassup_chat_is_stale(struct t_wassup_chat *chat)
{
    int days;

    if (!chat)
        return 0;
    days = weechat_config_integer(wassup_config.look_hide_after_days);
    if (days <= 0 || chat->last_ts <= 0)
        return 0;
    return chat->last_ts <
           (long long)time(NULL) - (long long)days * 86400;
}

static void
wassup_chat_apply_visibility(struct t_wassup_chat *chat)
{
    int hidden;

    if (!chat || !chat->buffer)
        return;
    hidden = wassup_chat_is_stale(chat) || chat->archived;
    /* Never hide the buffer the user is looking at. */
    if (weechat_current_buffer() == chat->buffer)
        hidden = 0;
    weechat_buffer_set(chat->buffer, "hidden", hidden ? "1" : "0");
}

static int
wassup_chat_input_cb(const void *pointer, void *data,
                     struct t_gui_buffer *buffer, const char *input)
{
    struct t_wassup_chat *chat = (struct t_wassup_chat *)pointer;

    (void)data;
    (void)buffer;
    if (!chat || !input || !input[0])
        return WEECHAT_RC_OK;
    if (chat->kind && strcmp(chat->kind, "channel") == 0)
    {
        wassup_error("WhatsApp channels are read-only");
        return WEECHAT_RC_OK_EAT;
    }
    if (chat->reply_to_id)
    {
        wassup_chat_send_reply(chat, input);
        return WEECHAT_RC_OK;
    }
    if (chat->edit_id)
    {
        wassup_chat_send_edit(chat, input);
        return WEECHAT_RC_OK;
    }
    wassup_chat_send_text(chat, input);
    return WEECHAT_RC_OK;
}

static int
wassup_chat_close_cb(const void *pointer, void *data,
                     struct t_gui_buffer *buffer)
{
    struct t_wassup_chat *chat = (struct t_wassup_chat *)pointer;

    (void)data;
    (void)buffer;
    if (chat)
    {
        if (chat->history_messages)
            chat->history_loaded = 0;
        wassup_chat_reset_typing(chat);
        wassup_chat_stop_history(chat);
        chat->buffer = NULL;
    }
    return WEECHAT_RC_OK;
}

static int
wassup_buffer_switch_cb(const void *pointer, void *data,
                        const char *signal, const char *type_data,
                        void *signal_data)
{
    struct t_gui_buffer *buffer = (struct t_gui_buffer *)signal_data;
    struct t_wassup_chat *chat;

    (void)pointer;
    (void)data;
    (void)signal;
    (void)type_data;

    chat = wassup_chat_from_buffer(buffer);
    if (wassup_unloading)
        return WEECHAT_RC_OK;
    if (wassup_account)
    {
        struct t_wassup_chat *item;

        for (item = wassup_account->chats; item; item = item->next_chat)
            wassup_chat_apply_visibility(item);
    }
    if (!chat)
        return WEECHAT_RC_OK;

    if (chat->unread > 0)
        wassup_chat_set_title(chat);
    if (chat->needs_sync && !chat->resync_sent)
    {
        if (wassup_chat_resync(chat, 100) == 0)
        {
            weechat_printf(chat->buffer,
                           "%sweewassup: repairing sender names from the "
                           "phone...", weechat_prefix("network"));
            return WEECHAT_RC_OK;
        }
    }
    if (!chat->history_loaded && !chat->history_pending)
    {
        wassup_chat_request_history(chat, 0);
    }
    wassup_chat_send_read(chat);
    wassup_chat_request_presence(chat);
    return WEECHAT_RC_OK;
}

struct t_wassup_chat *
wassup_chat_from_buffer(struct t_gui_buffer *buffer)
{
    const char *jid;

    if (!buffer)
        return NULL;
    jid = weechat_buffer_get_string(buffer, "localvar_wassup_jid");
    if (!jid || !jid[0])
        return NULL;
    return wassup_chat_search(wassup_account, jid);
}

int
wassup_is_chat_buffer(struct t_gui_buffer *buffer)
{
    const char *jid;

    if (!buffer)
        return 0;
    jid = weechat_buffer_get_string(buffer, "localvar_wassup_jid");
    return (jid && jid[0]) ? 1 : 0;
}

static int
wassup_nicklist_name_ok(const char *name)
{
    const unsigned char *p;
    int has_letter = 0;

    if (!name || !name[0] || strchr(name, '@'))
        return 0;
    for (p = (const unsigned char *)name; *p; p++)
    {
        if ((*p >= 'A' && *p <= 'Z') || (*p >= 'a' && *p <= 'z') ||
            *p >= 0x80)
            has_letter = 1;
    }
    return has_letter;
}

void
wassup_server_nicklist_refresh(struct t_wassup_account *account)
{
    struct t_wassup_chat *chat;
    struct t_gui_nick_group *group;
    int online, offline, pass;

    if (!account || !account->server_buffer)
        return;
    weechat_nicklist_remove_all(account->server_buffer);
    for (pass = 2; pass >= 0; pass--)
    {
        online = 0;
        offline = 0;
        for (chat = account->chats; chat; chat = chat->next_chat)
        {
            int state;

            if (!chat->kind || strcmp(chat->kind, "dm") != 0)
                continue;
            state = chat->online > 0 ? 2 : (chat->online == 0 ? 1 : 0);
            if (state != pass)
                continue;
            if (pass == 2)
                online++;
            else if (pass == 1)
                offline++;
        }
        if ((pass == 2 && online == 0) || (pass == 1 && offline == 0))
            continue;
        if (pass == 0)
        {
            int unknown = 0;

            for (chat = account->chats; chat; chat = chat->next_chat)
                if (chat->kind && strcmp(chat->kind, "dm") == 0 &&
                    chat->online < 0)
                    unknown++;
            if (unknown == 0)
                continue;
        }
        group = weechat_nicklist_add_group(
            account->server_buffer, NULL,
            pass == 2 ? "000|Online"
                      : (pass == 1 ? "001|Offline" : "002|Unknown"),
            "default", 1);
        if (!group)
            continue;
        for (chat = account->chats; chat; chat = chat->next_chat)
        {
            const char *name;
            const char *prefix;
            const char *prefix_color;
            const char *nick_color;
            char clean[128];
            int state;

            if (!chat->kind || strcmp(chat->kind, "dm") != 0)
                continue;
            state = chat->online > 0 ? 2 : (chat->online == 0 ? 1 : 0);
            if (state != pass)
                continue;
            name = (chat->name && chat->name[0]) ? chat->name : chat->jid;
            snprintf(clean, sizeof(clean), "%s", name ? name : "?");
            wassup_utf8_fix(clean);
            wassup_utf8_trim(clean);
            if (!wassup_nicklist_name_ok(clean))
                continue;
            if (pass == 2)
            {
                prefix = "●";
                prefix_color = "green";
                nick_color = "cyan";
            }
            else if (pass == 1 && chat->last_seen > 0)
            {
                prefix = "◐";
                prefix_color = "yellow";
                nick_color = "darkgray";
            }
            else if (pass == 1)
            {
                prefix = "○";
                prefix_color = "darkgray";
                nick_color = "darkgray";
            }
            else
            {
                prefix = "·";
                prefix_color = "darkgray";
                nick_color = "darkgray";
            }
            weechat_nicklist_add_nick(account->server_buffer, group, clean,
                                      nick_color, prefix, prefix_color, 1);
        }
    }
}

struct t_gui_buffer *
wassup_server_buffer_create(struct t_wassup_account *account)
{
    struct t_gui_buffer *buffer;

    if (!account)
        return NULL;
    if (account->server_buffer)
        return account->server_buffer;

    buffer = weechat_buffer_new("server.default", NULL, NULL, NULL, NULL,
                                NULL, NULL);
    if (!buffer)
    {
        wassup_error("failed to create server buffer");
        return NULL;
    }
    weechat_buffer_set(buffer, "localvar_set_type", "server");
    weechat_buffer_set(buffer, "localvar_set_server", "default");
    weechat_buffer_set(buffer, "localvar_set_wassup_account", "default");
    weechat_buffer_set(buffer, "short_name", "wa");
    weechat_buffer_set(buffer, "title", "WhatsApp");
    weechat_buffer_set(buffer, "nicklist", "1");
    weechat_buffer_set(buffer, "nicklist_display_groups", "0");
    account->server_buffer = buffer;
    wassup_server_nicklist_refresh(account);
    return buffer;
}

void
wassup_buffers_close_all(struct t_wassup_account *account)
{
    struct t_wassup_chat *chat, *next;

    if (!account)
        return;
    /* Close first, free second: buffer close callbacks and buffer_switch
     * signals may still run while the chat model is being torn down. */
    for (chat = account->chats; chat; chat = chat->next_chat)
    {
        if (chat->buffer)
        {
            wassup_chat_reset_typing(chat);
            weechat_buffer_close(chat->buffer);
            chat->buffer = NULL;
        }
    }
    for (chat = account->chats; chat; chat = next)
    {
        next = chat->next_chat;
        wassup_chat_stop_history(chat);
        free(chat->jid);
        free(chat->name);
        free(chat->kind);
        free(chat->last_in_id);
        free(chat->last_in_sender);
        free(chat->reply_to_id);
        free(chat->reply_to_sender);
        free(chat->edit_id);
        free(chat->presence);
        free(chat);
    }
    account->chats = NULL;
    if (account->server_buffer)
    {
        weechat_buffer_close(account->server_buffer);
        account->server_buffer = NULL;
    }
}

void
wassup_chat_hook_switch(void)
{
    weechat_hook_signal("buffer_switch",
                        &wassup_buffer_switch_cb, NULL, NULL);
}
