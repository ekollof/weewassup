#ifndef WEEWASSUP_PREVIEW_H
#define WEEWASSUP_PREVIEW_H

#include <weechat/weechat-plugin.h>

void wassup_preview_init(void);
void wassup_preview_shutdown(void);
int wassup_preview_pending(struct t_gui_buffer *buffer);
void wassup_preview_local_file(struct t_gui_buffer *buffer, const char *path,
                               const char *mime);

/* Hex-encoded path tag consumed by the clickable icat patch and by the
 * mouse handler. Caller frees. */
char *wassup_file_tag(const char *path);

/* Open the first file path found in mouse/cursor line tags. Returns 1 when a
 * path was handled. */
int wassup_open_file_from_tags(struct t_gui_buffer *buffer, const char *tags);

#endif /* WEEWASSUP_PREVIEW_H */
