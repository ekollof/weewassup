#ifndef WEEWASSUP_PICKER_H
#define WEEWASSUP_PICKER_H

#include <stddef.h>

struct wassup_picker_entry
{
    char label[192];
    char sublabel[192];
    char value[256];
    char aux[256];
    int value_int;
    int selectable;
};

typedef void (*wassup_picker_select_cb)(const struct wassup_picker_entry *entry,
                                        void *data);
typedef void (*wassup_picker_close_cb)(void *data);

int wassup_picker_open(const char *name, const char *title,
                       const struct wassup_picker_entry *entries,
                       size_t count,
                       wassup_picker_select_cb on_select,
                       wassup_picker_close_cb on_close, void *data);
void wassup_picker_nav(const char *action);
void wassup_picker_shutdown(void);

#endif
