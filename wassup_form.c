#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <weechat/weechat-plugin.h>

#include "weewassup.h"
#include "wassup_form.h"

struct t_wassup_form
{
    struct t_gui_buffer *buffer;
    struct wassup_form_field *fields;
    size_t count;
    int current;
    int closing;
    char title[192];
    char error[256];
    wassup_form_submit_cb submit;
    wassup_form_close_cb close;
    void *data;
};

static struct t_wassup_form *wassup_form_active;

static void wassup_form_free(struct t_wassup_form *form)
{
    if (!form)
        return;
    if (wassup_form_active == form)
        wassup_form_active = NULL;
    free(form->fields);
    free(form);
}

static void wassup_form_render(struct t_wassup_form *form)
{
    char line[1024];
    size_t i;
    int y = 0;

    if (!form || !form->buffer)
        return;
    weechat_buffer_clear(form->buffer);
    snprintf(line, sizeof(line), "%s%s%s", weechat_color("bold"),
             form->title, weechat_color("reset"));
    weechat_printf_y(form->buffer, y++, "%s", line);
    for (i = 0; i < form->count; i++)
    {
        snprintf(line, sizeof(line), "  %zu. %s: %s", i + 1,
                 form->fields[i].label, form->fields[i].value);
        wassup_utf8_fix(line);
        wassup_utf8_trim(line);
        weechat_printf_y(form->buffer, y++, "%s", line);
    }
    weechat_printf_y(form->buffer, y++, " ");
    if (form->error[0])
    {
        weechat_printf_y(form->buffer, y++, "%sError: %s%s",
                         weechat_color("red"), form->error,
                         weechat_color("reset"));
    }
    if (form->current >= 0 && (size_t)form->current < form->count)
    {
        snprintf(line, sizeof(line), "Editing %d. %s", form->current + 1,
                 form->fields[form->current].label);
        weechat_printf_y(form->buffer, y++, "%s", line);
        weechat_printf_y(form->buffer, y++,
                         "Enter a value, empty to keep it, :clear to empty it.");
    }
    else
    {
        weechat_printf_y(form->buffer, y++,
                         "Review your answers, then type :submit.");
    }
    weechat_printf_y(form->buffer, y++, "%s",
                     ":edit NUMBER  revisit a field    :review  show answers");
    weechat_printf_y(form->buffer, y++, "%s",
                     ":submit  send    :cancel  discard");
}

static void wassup_form_next(struct t_wassup_form *form)
{
    if (form->current < 0)
        return;
    if ((size_t)(form->current + 1) >= form->count)
        form->current = -1;
    else
        form->current++;
    wassup_form_render(form);
}

static void wassup_form_close(struct t_wassup_form *form, int notify)
{
    wassup_form_close_cb cb = NULL;
    void *cb_data = NULL;
    struct t_gui_buffer *buffer;

    if (!form || form->closing)
        return;
    form->closing = 1;
    if (wassup_form_active == form)
        wassup_form_active = NULL;
    if (notify)
    {
        cb = form->close;
        cb_data = form->data;
    }
    buffer = form->buffer;
    form->buffer = NULL;
    if (cb)
        cb(cb_data);
    if (buffer)
        weechat_buffer_close(buffer);
    else
        wassup_form_free(form);
}

static int wassup_form_input_cb(const void *pointer, void *data,
                                struct t_gui_buffer *buffer, const char *input)
{
    struct t_wassup_form *form = (struct t_wassup_form *)pointer;
    const char *value = input ? input : "";
    char error[256];

    (void)data;
    (void)buffer;
    if (!form || form->closing)
        return WEECHAT_RC_OK;
    weechat_buffer_set(form->buffer, "input", "");
    form->error[0] = '\0';
    if (strcmp(value, ":cancel") == 0)
    {
        wassup_form_close(form, 1);
        return WEECHAT_RC_OK;
    }
    if (strcmp(value, ":review") == 0)
    {
        form->current = -1;
        wassup_form_render(form);
        return WEECHAT_RC_OK;
    }
    if (strncmp(value, ":edit ", 6) == 0)
    {
        char *end = NULL;
        long index = strtol(value + 6, &end, 10);

        if (!end || *end != '\0' || index < 1 ||
            (size_t)index > form->count)
        {
            snprintf(form->error, sizeof(form->error),
                     "choose a field number between 1 and %zu", form->count);
        }
        else
        {
            form->current = (int)index - 1;
        }
        wassup_form_render(form);
        return WEECHAT_RC_OK;
    }
    if (strcmp(value, ":submit") == 0)
    {
        if (form->submit)
        {
            error[0] = '\0';
            if (form->submit(form->fields, form->count, form->data, error,
                             sizeof(error)) != 0)
            {
                snprintf(form->error, sizeof(form->error), "%s",
                         error[0] ? error : "cannot submit");
                wassup_form_render(form);
                return WEECHAT_RC_OK;
            }
        }
        wassup_form_close(form, 0);
        return WEECHAT_RC_OK;
    }
    if (form->current < 0 || (size_t)form->current >= form->count)
    {
        snprintf(form->error, sizeof(form->error),
                 "use :edit NUMBER or :submit");
        wassup_form_render(form);
        return WEECHAT_RC_OK;
    }
    if (value[0] == '\0')
    {
        wassup_form_next(form);
        return WEECHAT_RC_OK;
    }
    if (strcmp(value, ":clear") == 0)
    {
        form->fields[form->current].value[0] = '\0';
    }
    else
    {
        snprintf(form->fields[form->current].value,
                 sizeof(form->fields[form->current].value), "%s", value);
        wassup_utf8_fix(form->fields[form->current].value);
        wassup_utf8_trim(form->fields[form->current].value);
    }
    wassup_form_next(form);
    return WEECHAT_RC_OK;
}

static int wassup_form_buffer_close_cb(const void *pointer, void *data,
                                       struct t_gui_buffer *buffer)
{
    struct t_wassup_form *form = (struct t_wassup_form *)pointer;

    (void)data;
    (void)buffer;
    if (!form)
        return WEECHAT_RC_OK;
    if (!form->closing && form->close)
    {
        wassup_form_close_cb cb = form->close;
        void *cb_data = form->data;

        form->close = NULL;
        cb(cb_data);
    }
    wassup_form_free(form);
    return WEECHAT_RC_OK;
}

int wassup_form_open(const char *name, const char *title,
                     const struct wassup_form_field *fields, size_t count,
                     wassup_form_submit_cb submit,
                     wassup_form_close_cb close, void *data)
{
    struct t_wassup_form *form;
    char full_name[256];
    char command[320];
    size_t i;

    if (!name || !fields || count == 0)
        return 0;
    if (wassup_form_active)
        wassup_form_close(wassup_form_active, 1);
    form = calloc(1, sizeof(*form));
    if (!form)
        return 0;
    form->fields = calloc(count, sizeof(*form->fields));
    if (!form->fields)
    {
        free(form);
        return 0;
    }
    form->count = count;
    for (i = 0; i < count; i++)
        form->fields[i] = fields[i];
    form->current = 0;
    form->submit = submit;
    form->close = close;
    form->data = data;
    snprintf(form->title, sizeof(form->title), "%s", title ? title : "");
    snprintf(full_name, sizeof(full_name), "%s.form.%s",
             WEEWASSUP_PLUGIN_NAME, name);
    form->buffer = weechat_buffer_new(full_name, &wassup_form_input_cb, form,
                                      NULL, &wassup_form_buffer_close_cb, form,
                                      NULL);
    if (!form->buffer)
    {
        wassup_form_free(form);
        return 0;
    }
    weechat_buffer_set(form->buffer, "type", "free");
    weechat_buffer_set(form->buffer, "title", form->title);
    weechat_buffer_set(form->buffer, "localvar_set_no_log", "1");
    weechat_buffer_set(form->buffer, "input_multiline", "0");
    weechat_buffer_set(form->buffer, "input_get_empty", "1");
    weechat_buffer_set(form->buffer, "input_get_any_user_data", "1");
    wassup_form_active = form;
    wassup_form_render(form);
    snprintf(command, sizeof(command), "/buffer %s", full_name);
    weechat_command(form->buffer, command);
    return 1;
}

void wassup_form_shutdown(void)
{
    if (wassup_form_active)
        wassup_form_close(wassup_form_active, 0);
}
