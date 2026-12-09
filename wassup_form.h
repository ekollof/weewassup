#ifndef WEEWASSUP_FORM_H
#define WEEWASSUP_FORM_H

#include <stddef.h>

struct wassup_form_field
{
    char label[160];
    char value[512];
};

typedef int (*wassup_form_submit_cb)(const struct wassup_form_field *fields,
                                     size_t count, void *data, char *error,
                                     size_t error_size);
typedef void (*wassup_form_close_cb)(void *data);

int wassup_form_open(const char *name, const char *title,
                     const struct wassup_form_field *fields, size_t count,
                     wassup_form_submit_cb submit,
                     wassup_form_close_cb close, void *data);
void wassup_form_shutdown(void);

#endif
