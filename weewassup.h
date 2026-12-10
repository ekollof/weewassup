#ifndef WEEWASSUP_H
#define WEEWASSUP_H

#include <weechat/weechat-plugin.h>

#define WEEWASSUP_VERSION "0.1.0"
#define WEEWASSUP_PLUGIN_NAME "weewassup"

struct json_object;
struct t_wassup_chat;
struct t_wassup_account;

struct t_wassup_config
{
    struct t_config_file *file;
    struct t_config_section *section_daemon;
    struct t_config_section *section_look;

    struct t_config_option *daemon_path;
    struct t_config_option *daemon_socket;
    struct t_config_option *daemon_state_dir;
    struct t_config_option *daemon_auto_start;
    struct t_config_option *daemon_auto_connect;

    struct t_config_option *look_history_count;
    struct t_config_option *look_debug;
    struct t_config_option *look_read_on_focus;
    struct t_config_option *look_icat_enabled;
    struct t_config_option *look_icat_history_media;
    struct t_config_option *look_create_buffers;
    struct t_config_option *look_hide_after_days;
    struct t_config_option *look_color_nick;
    struct t_config_option *look_color_self;
    struct t_config_option *look_color_system;
    struct t_config_option *look_color_error;
    struct t_config_option *look_presence_auto_subscribe;
    struct t_config_option *look_media_max_age_days;
    struct t_config_option *look_media_max_size_mib;
    struct t_config_option *look_notify_policy;
};

struct t_wassup_chat
{
    struct t_wassup_account *account;
    char *jid;
    char *name;
    char *kind; /* "dm" or "group" */
    struct t_gui_buffer *buffer;
    char *last_in_id;
    char *last_in_sender;
    char *reply_to_id;
    char *reply_to_sender;
    char *edit_id;
    char *presence;
    long long last_in_ts;
    long long last_ts;
    int unread;
    int muted;
    int archived;
    int pinned;
    int online; /* -1 unknown, 0 offline, 1 online */
    long long last_seen;
    int history_loaded;
    int history_pending;
    int history_limit;
    struct t_hook *history_timer;
    struct json_object *history_messages;
    size_t history_index;
    int history_printed;
    int needs_sync;
    int resync_sent;
    struct t_wassup_chat *next_chat;
    struct t_wassup_chat *prev_chat;
};

struct t_wassup_account
{
    char *name;
    char *state;
    char *me;
    struct t_gui_buffer *server_buffer;
    struct t_wassup_chat *chats;
    int next_request_id;
    int pending_login;
    int spawn_attempts;
    struct t_hook *spawn_timer;
    char *resync_jid;
};

extern struct t_weechat_plugin *weechat_plugin;
extern struct t_wassup_config wassup_config;
extern struct t_wassup_account *wassup_account;
extern int wassup_unloading;

/* weewassup.c */
struct json_object *wassup_request_new(struct t_wassup_account *account,
                                       const char *cmd);
int wassup_request_send(struct t_wassup_account *account,
                        struct json_object *request);
void wassup_printf(const char *fmt, ...);
void wassup_error(const char *fmt, ...);
int wassup_handle_line(const char *line);
void wassup_daemon_connect(int login);
void wassup_daemon_disconnect_notice(void);
void wassup_resolve_socket(char *out, size_t out_size);
void wassup_resolve_state_dir(char *out, size_t out_size);

/* wassup_ipc.c */
int wassup_ipc_connect(const char *path);
void wassup_ipc_close(void);
int wassup_ipc_is_connected(void);
int wassup_ipc_send_json(struct json_object *obj);

/* wassup_chat.c */
struct t_wassup_chat *wassup_chat_search(struct t_wassup_account *account,
                                         const char *jid);
struct t_wassup_chat *wassup_chat_ensure(struct t_wassup_account *account,
                                         const char *jid,
                                         const char *name,
                                         const char *kind,
                                         int create_buffer);
void wassup_chat_update(struct t_wassup_account *account,
                        const char *jid, const char *name, const char *kind,
                        int unread, long long last_ts);
void wassup_chat_print(struct t_wassup_chat *chat, long long ts, int from_me,
                       const char *sender_name, const char *text, const char *id,
                       const char *reactions, int history, int mentions_me,
                       int status);
void wassup_chat_update_reactions(struct t_wassup_chat *chat, const char *id,
                                  const char *text, const char *reactions);
void wassup_chat_update_status(struct t_wassup_chat *chat, const char *id,
                               int status);
void wassup_chat_set_typing(struct t_wassup_chat *chat, const char *nick,
                            const char *state);
void wassup_chat_reset_typing(struct t_wassup_chat *chat);
void wassup_chat_request_presence(struct t_wassup_chat *chat);
void wassup_chat_set_presence(struct t_wassup_chat *chat, const char *text);
void wassup_chats_clear_presence(struct t_wassup_account *account);
void wassup_server_nicklist_refresh(struct t_wassup_account *account);
void wassup_chat_forget(struct t_wassup_account *account, const char *jid);
void wassup_chat_clear(struct t_wassup_chat *chat);
void wassup_chat_reload(struct t_wassup_chat *chat);
void wassup_chat_reload_limit(struct t_wassup_chat *chat, int count);
void wassup_chat_send_reply(struct t_wassup_chat *chat, const char *text);
void wassup_chat_set_reply_target(struct t_wassup_chat *chat, const char *id,
                                  const char *sender);
void wassup_chat_clear_reply_target(struct t_wassup_chat *chat);
void wassup_chat_set_edit_target(struct t_wassup_chat *chat, const char *id);
void wassup_chat_clear_edit_target(struct t_wassup_chat *chat);
void wassup_chat_send_edit(struct t_wassup_chat *chat, const char *text);
void wassup_chat_print_history(struct t_wassup_chat *chat,
                               struct json_object *messages);
void wassup_chat_print_media(struct t_wassup_chat *chat, const char *path,
                             const char *mime, const char *name, long long size);
void wassup_chat_rename_sender(const char *jid, const char *name);
void wassup_utf8_trim(char *s);
void wassup_utf8_fix(char *s);
int wassup_chat_resync(struct t_wassup_chat *chat, int count);
void wassup_chat_request_history(struct t_wassup_chat *chat, int limit);
void wassup_chat_send_read(struct t_wassup_chat *chat);
void wassup_chat_hook_switch(void);
void wassup_chat_send_text(struct t_wassup_chat *chat, const char *text);
struct t_wassup_chat *wassup_chat_from_buffer(struct t_gui_buffer *buffer);
struct t_gui_buffer *wassup_server_buffer_create(struct t_wassup_account *account);
void wassup_buffers_close_all(struct t_wassup_account *account);
int wassup_is_chat_buffer(struct t_gui_buffer *buffer);

#endif /* WEEWASSUP_H */
