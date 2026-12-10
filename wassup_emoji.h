#ifndef WEEWASSUP_EMOJI_H
#define WEEWASSUP_EMOJI_H

struct t_gui_completion;

void wassup_emoji_load(void);
void wassup_emoji_unload(void);
char *wassup_emoji_replace(const char *text);
void wassup_emoji_completion(struct t_gui_completion *completion);
int wassup_emoji_count(void);

typedef void (*wassup_emoji_each_cb)(const char *name, const char *unicode,
                                     void *data);
/* Calls cb for every loaded emoji in name order. */
void wassup_emoji_foreach(wassup_emoji_each_cb cb, void *data);

#endif
