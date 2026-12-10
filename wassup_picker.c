#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <weechat/weechat-plugin.h>

#include "weewassup.h"
#include "wassup_picker.h"

struct t_wassup_picker
{
    struct t_gui_buffer *buffer;
    struct t_hook *filter_hook;
    struct wassup_picker_entry *entries;
    size_t count;
    int *visible;
    size_t visible_count;
    char title[192];
    char filter[128];
    int selected;
    int scroll_top;
    int closing;
    wassup_picker_select_cb on_select;
    wassup_picker_close_cb on_close;
    void *data;
};

static struct t_wassup_picker *wassup_picker_active;

static int wassup_picker_page_size(void)
{
    struct t_gui_window *window = weechat_current_window();
    int height = 20;

    if (window)
    {
        int chat_height = weechat_window_get_integer(window, "win_chat_height");
        if (chat_height > 0)
            height = chat_height;
    }
    return height > 1 ? height - 1 : 10;
}

static void wassup_picker_redraw(struct t_wassup_picker *picker);
static void wassup_picker_confirm(struct t_wassup_picker *picker);

static int wassup_picker_key_cb(const void *pointer, void *data,
                                struct t_gui_buffer *buffer, const char *input)
{
    struct t_wassup_picker *picker = (struct t_wassup_picker *)pointer;

    (void)data;
    (void)buffer;
    (void)input;
    if (picker && picker->buffer &&
        weechat_current_buffer() == picker->buffer)
        wassup_picker_confirm(picker);
    return WEECHAT_RC_OK;
}

static int wassup_picker_signal_cb(const void *pointer, void *data,
                                   const char *signal, const char *type_data,
                                   void *signal_data)
{
    struct t_wassup_picker *picker = (struct t_wassup_picker *)pointer;
    const char *input;

    (void)data;
    (void)signal;
    (void)type_data;
    (void)signal_data;
    if (!picker || !picker->buffer ||
        weechat_current_buffer() != picker->buffer)
        return WEECHAT_RC_OK;
    input = weechat_buffer_get_string(picker->buffer, "input");
    snprintf(picker->filter, sizeof(picker->filter), "%s", input ? input : "");
    wassup_utf8_fix(picker->filter);
    wassup_utf8_trim(picker->filter);
    wassup_picker_redraw(picker);
    return WEECHAT_RC_OK;
}

static void wassup_picker_refilter(struct t_wassup_picker *picker)
{
    size_t i;

    picker->visible_count = 0;
    for (i = 0; i < picker->count; i++)
    {
        const struct wassup_picker_entry *entry = &picker->entries[i];
        int match = !picker->filter[0] || !entry->selectable ||
                    (weechat_strcasestr(entry->label, picker->filter) != NULL) ||
                    (weechat_strcasestr(entry->sublabel, picker->filter) != NULL);

        if (match)
            picker->visible[picker->visible_count++] = (int)i;
    }
    picker->selected = -1;
    for (i = 0; i < picker->visible_count; i++)
    {
        if (picker->entries[picker->visible[i]].selectable)
        {
            picker->selected = (int)i;
            break;
        }
    }
    picker->scroll_top = 0;
    if (picker->selected > 0)
    {
        int page = wassup_picker_page_size();
        if (picker->selected >= page)
            picker->scroll_top = picker->selected - page + 1;
    }
    wassup_picker_redraw(picker);
}

static void wassup_picker_ensure_visible(struct t_wassup_picker *picker)
{
    int page = wassup_picker_page_size();
    int max_top;

    if (picker->selected < 0)
    {
        picker->scroll_top = 0;
        return;
    }
    if (picker->selected < picker->scroll_top)
        picker->scroll_top = picker->selected;
    else if (picker->selected >= picker->scroll_top + page)
        picker->scroll_top = picker->selected - page + 1;
    max_top = (int)picker->visible_count - page;
    if (max_top < 0)
        max_top = 0;
    if (picker->scroll_top > max_top)
        picker->scroll_top = max_top;
    if (picker->scroll_top < 0)
        picker->scroll_top = 0;
}

static void wassup_picker_redraw(struct t_wassup_picker *picker)
{
    int page, row, y;
    char line[512];

    if (!picker || !picker->buffer)
        return;
    weechat_buffer_clear(picker->buffer);
    snprintf(line, sizeof(line), "%s%s%s  %s[Enter=select  up/down=navigate  "
             "type to filter  Esc=cancel]%s",
             weechat_color("bold"), picker->title, weechat_color("reset"),
             weechat_color("darkgray"), weechat_color("reset"));
    if (picker->filter[0])
    {
        size_t used = strlen(line);
        snprintf(line + used, sizeof(line) - used, "  %s[filter: %s]%s",
                 weechat_color("yellow"), picker->filter,
                 weechat_color("reset"));
    }
    wassup_utf8_fix(line);
    wassup_utf8_trim(line);
    weechat_printf_y(picker->buffer, 0, "%s", line);

    if (picker->visible_count == 0)
    {
        weechat_printf_y(picker->buffer, 1, "%s  (no matches)%s",
                         weechat_color("darkgray"), weechat_color("reset"));
        return;
    }
    page = wassup_picker_page_size();
    wassup_picker_ensure_visible(picker);
    y = 1;
    for (row = picker->scroll_top;
         row < (int)picker->visible_count && y <= page; row++, y++)
    {
        const struct wassup_picker_entry *entry =
            &picker->entries[picker->visible[row]];
        int selected = row == picker->selected;

        if (!entry->selectable)
        {
            snprintf(line, sizeof(line), "%s  %s%s",
                     weechat_color("darkgray"), entry->label,
                     weechat_color("reset"));
        }
        else if (entry->sublabel[0])
        {
            snprintf(line, sizeof(line), "%s  %s  %s%s%s%s",
                     selected ? weechat_color("reverse") : "",
                     entry->label,
                     weechat_color(selected ? "reverse" : "darkgray"),
                     entry->sublabel,
                     weechat_color("reset"),
                     selected ? weechat_color("reverse") : "");
        }
        else
        {
            snprintf(line, sizeof(line), "%s  %s%s",
                     selected ? weechat_color("reverse") : "",
                     entry->label, weechat_color("reset"));
        }
        wassup_utf8_fix(line);
        wassup_utf8_trim(line);
        weechat_printf_y(picker->buffer, y, "%s", line);
    }
}

static void wassup_picker_free(struct t_wassup_picker *picker)
{
    if (!picker)
        return;
    if (picker->filter_hook)
        weechat_unhook(picker->filter_hook);
    if (wassup_picker_active == picker)
        wassup_picker_active = NULL;
    free(picker->entries);
    free(picker->visible);
    free(picker);
}

static int wassup_picker_buffer_close_cb(const void *pointer, void *data,
                                         struct t_gui_buffer *buffer)
{
    struct t_wassup_picker *picker = (struct t_wassup_picker *)pointer;

    (void)data;
    (void)buffer;
    if (!picker)
        return WEECHAT_RC_OK;
    if (!picker->closing && picker->on_close)
    {
        wassup_picker_close_cb cb = picker->on_close;
        void *cb_data = picker->data;

        picker->on_close = NULL;
        cb(cb_data);
    }
    wassup_picker_free(picker);
    return WEECHAT_RC_OK;
}

static void wassup_picker_close(struct t_wassup_picker *picker, int notify)
{
    wassup_picker_close_cb cb = NULL;
    void *cb_data = NULL;
    struct t_gui_buffer *buffer;

    if (!picker || picker->closing)
        return;
    picker->closing = 1;
    if (wassup_picker_active == picker)
        wassup_picker_active = NULL;
    if (picker->filter_hook)
    {
        weechat_unhook(picker->filter_hook);
        picker->filter_hook = NULL;
    }
    if (notify)
    {
        cb = picker->on_close;
        cb_data = picker->data;
        picker->on_close = NULL;
    }
    buffer = picker->buffer;
    picker->buffer = NULL;
    if (cb)
        cb(cb_data);
    if (buffer)
        weechat_buffer_close(buffer);
    else
        wassup_picker_free(picker);
}

static void wassup_picker_move(struct t_wassup_picker *picker, int delta)
{
    size_t steps;

    if (!picker || picker->visible_count == 0 || picker->selected < 0)
        return;
    for (steps = 0; steps < picker->visible_count; steps++)
    {
        int next = picker->selected + delta;
        if (next < 0)
            next = (int)picker->visible_count - 1;
        else if (next >= (int)picker->visible_count)
            next = 0;
        picker->selected = next;
        if (picker->entries[picker->visible[next]].selectable)
            break;
    }
    wassup_picker_redraw(picker);
}

static void wassup_picker_confirm(struct t_wassup_picker *picker)
{
    struct wassup_picker_entry chosen;
    wassup_picker_select_cb select_cb;
    wassup_picker_close_cb close_cb;
    void *cb_data;

    if (!picker || picker->selected < 0 ||
        picker->selected >= (int)picker->visible_count)
    {
        wassup_picker_close(picker, 1);
        return;
    }
    chosen = picker->entries[picker->visible[picker->selected]];
    if (!chosen.selectable)
        return;
    select_cb = picker->on_select;
    close_cb = picker->on_close;
    cb_data = picker->data;
    picker->on_select = NULL;
    picker->on_close = NULL;
    wassup_picker_close(picker, 0);
    if (close_cb)
        close_cb(cb_data);
    if (select_cb)
        select_cb(&chosen, cb_data);
}

int wassup_picker_open(const char *name, const char *title,
                       const struct wassup_picker_entry *entries,
                       size_t count,
                       wassup_picker_select_cb on_select,
                       wassup_picker_close_cb on_close, void *data)
{
    struct t_wassup_picker *picker;
    char full_name[256];
    char command[320];
    size_t i;

    if (!name || !entries || count == 0)
        return 0;
    if (wassup_picker_active)
        wassup_picker_close(wassup_picker_active, 1);
    if (count > 4096)
        count = 4096;
    picker = calloc(1, sizeof(*picker));
    if (!picker)
        return 0;
    picker->entries = calloc(count, sizeof(*picker->entries));
    picker->visible = calloc(count, sizeof(*picker->visible));
    if (!picker->entries || !picker->visible)
    {
        free(picker->entries);
        free(picker->visible);
        free(picker);
        return 0;
    }
    picker->count = count;
    for (i = 0; i < count; i++)
        picker->entries[i] = entries[i];
    snprintf(picker->title, sizeof(picker->title), "%s", title ? title : "");
    picker->on_select = on_select;
    picker->on_close = on_close;
    picker->data = data;
    snprintf(full_name, sizeof(full_name), "%s.picker.%s",
             WEEWASSUP_PLUGIN_NAME, name);
    picker->buffer = weechat_buffer_new(full_name, &wassup_picker_key_cb,
                                        picker, NULL,
                                        &wassup_picker_buffer_close_cb, picker,
                                        NULL);
    if (!picker->buffer)
    {
        wassup_picker_free(picker);
        return 0;
    }
    weechat_buffer_set(picker->buffer, "type", "free");
    weechat_buffer_set(picker->buffer, "title", picker->title);
    weechat_buffer_set(picker->buffer, "key_bind_meta2-A",
                       "/cwassup-picker-nav up");
    weechat_buffer_set(picker->buffer, "key_bind_meta2-B",
                       "/cwassup-picker-nav down");
    weechat_buffer_set(picker->buffer, "key_bind_ctrl-M",
                       "/cwassup-picker-nav enter");
    weechat_buffer_set(picker->buffer, "key_bind_ctrl-J",
                       "/cwassup-picker-nav enter");
    weechat_buffer_set(picker->buffer, "key_bind_ctrl-[",
                       "/cwassup-picker-nav quit");
    picker->filter_hook = weechat_hook_signal("input_text_changed",
                                              &wassup_picker_signal_cb,
                                              picker, NULL);
    wassup_picker_active = picker;
    wassup_picker_refilter(picker);
    snprintf(command, sizeof(command), "/buffer %s", full_name);
    weechat_command(picker->buffer, command);
    return 1;
}

void wassup_picker_nav(const char *action)
{
    struct t_wassup_picker *picker = wassup_picker_active;

    if (!picker || !action)
        return;
    if (strcmp(action, "up") == 0)
        wassup_picker_move(picker, -1);
    else if (strcmp(action, "down") == 0)
        wassup_picker_move(picker, 1);
    else if (strcmp(action, "enter") == 0)
        wassup_picker_confirm(picker);
    else if (strcmp(action, "quit") == 0)
        wassup_picker_close(picker, 1);
}

void wassup_picker_shutdown(void)
{
    if (wassup_picker_active)
        wassup_picker_close(wassup_picker_active, 0);
}
