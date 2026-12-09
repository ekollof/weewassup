#ifndef WEEWASSUP_EMOJI_H
#define WEEWASSUP_EMOJI_H

struct t_gui_completion;

void wassup_emoji_load(void);
void wassup_emoji_unload(void);
char *wassup_emoji_replace(const char *text);
void wassup_emoji_completion(struct t_gui_completion *completion);

#endif
