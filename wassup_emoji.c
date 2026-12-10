#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#include <json-c/json.h>
#include <weechat/weechat-plugin.h>

#include "weewassup.h"
#include "wassup_emoji.h"

struct wassup_emoji_entry
{
    char *name;
    char *unicode;
    struct wassup_emoji_entry *next;
};

enum { WASSUP_EMOJI_BUCKETS = 512 };
static struct wassup_emoji_entry *wassup_emoji_buckets[WASSUP_EMOJI_BUCKETS];
static int wassup_emoji_total;

static unsigned int
wassup_emoji_hash(const char *name)
{
    unsigned int h = 5381;
    unsigned char c;

    while ((c = (unsigned char)*name++) != '\0')
        h = ((h << 5) + h) + c;
    return h % WASSUP_EMOJI_BUCKETS;
}

static void
wassup_emoji_add(const char *name, const char *unicode)
{
    struct wassup_emoji_entry *entry;
    unsigned int bucket;

    if (!name || !name[0] || !unicode || !unicode[0])
        return;
    bucket = wassup_emoji_hash(name);
    for (entry = wassup_emoji_buckets[bucket]; entry; entry = entry->next)
    {
        if (strcmp(entry->name, name) == 0)
        {
            free(entry->unicode);
            entry->unicode = strdup(unicode);
            return;
        }
    }
    entry = calloc(1, sizeof(*entry));
    if (!entry)
        return;
    entry->name = strdup(name);
    entry->unicode = strdup(unicode);
    if (!entry->name || !entry->unicode)
    {
        free(entry->name);
        free(entry->unicode);
        free(entry);
        return;
    }
    entry->next = wassup_emoji_buckets[bucket];
    wassup_emoji_buckets[bucket] = entry;
    wassup_emoji_total++;
}

static const char *
wassup_emoji_lookup(const char *name)
{
    struct wassup_emoji_entry *entry;

    for (entry = wassup_emoji_buckets[wassup_emoji_hash(name)]; entry;
         entry = entry->next)
    {
        if (strcmp(entry->name, name) == 0)
            return entry->unicode;
    }
    return NULL;
}

void
wassup_emoji_unload(void)
{
    int i;

    for (i = 0; i < WASSUP_EMOJI_BUCKETS; i++)
    {
        struct wassup_emoji_entry *entry, *next;

        for (entry = wassup_emoji_buckets[i]; entry; entry = next)
        {
            next = entry->next;
            free(entry->name);
            free(entry->unicode);
            free(entry);
        }
        wassup_emoji_buckets[i] = NULL;
    }
    wassup_emoji_total = 0;
}

void
wassup_emoji_load(void)
{
    char path[1024];
    const char *data_dir;
    const char *share_dir;
    struct json_object *root;

    wassup_emoji_unload();
    data_dir = weechat_info_get("weechat_data_dir", "");
    share_dir = weechat_info_get("weechat_sharedir", "");
    path[0] = '\0';
    if (data_dir && data_dir[0])
    {
        snprintf(path, sizeof(path), "%s/weemoji.json", data_dir);
        if (access(path, R_OK) != 0)
            path[0] = '\0';
    }
    if (!path[0] && share_dir && share_dir[0])
    {
        snprintf(path, sizeof(path), "%s/weemoji.json", share_dir);
        if (access(path, R_OK) != 0)
            path[0] = '\0';
    }
    if (!path[0])
        return;

    root = json_object_from_file(path);
    if (!root || !json_object_is_type(root, json_type_object))
    {
        wassup_error("failed to parse weemoji.json (%s)", path);
        if (root)
            json_object_put(root);
        return;
    }
    json_object_object_foreach(root, key, value)
    {
        struct json_object *unicode_obj = NULL;
        struct json_object *skins = NULL;

        if (!json_object_is_type(value, json_type_object))
            continue;
        if (json_object_object_get_ex(value, "unicode", &unicode_obj))
        {
            const char *unicode = json_object_get_string(unicode_obj);
            if (unicode && unicode[0])
                wassup_emoji_add(key, unicode);
        }
        if (json_object_object_get_ex(value, "skinVariations", &skins) &&
            json_object_is_type(skins, json_type_object))
        {
            json_object_object_foreach(skins, skin_key, skin)
            {
                struct json_object *name_obj = NULL;
                struct json_object *skin_unicode = NULL;
                const char *name = NULL;
                const char *unicode = NULL;

                (void)skin_key;
                if (!json_object_is_type(skin, json_type_object))
                    continue;
                if (json_object_object_get_ex(skin, "name", &name_obj))
                    name = json_object_get_string(name_obj);
                if (json_object_object_get_ex(skin, "unicode", &skin_unicode))
                    unicode = json_object_get_string(skin_unicode);
                if (name && unicode)
                    wassup_emoji_add(name, unicode);
            }
        }
    }
    json_object_put(root);
}

char *
wassup_emoji_replace(const char *text)
{
    const char *src;
    char *result;
    char *dst;

    if (!text)
        return strdup("");
    if (wassup_emoji_total == 0)
        return strdup(text);
    result = malloc(strlen(text) * 8 + 1);
    if (!result)
        return strdup(text);
    src = text;
    dst = result;
    while (*src)
    {
        if (*src == ':')
        {
            const char *end = strchr(src + 1, ':');
            size_t len = end ? (size_t)(end - src - 1) : 0;

            if (end && len > 0 && len < 64)
            {
                char shortcode[64];
                size_t i;
                int valid = 1;

                memcpy(shortcode, src + 1, len);
                shortcode[len] = '\0';
                for (i = 0; i < len; i++)
                {
                    char c = shortcode[i];
                    if (!((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
                          (c >= '0' && c <= '9') || c == '_' || c == '+' ||
                          c == '-'))
                    {
                        valid = 0;
                        break;
                    }
                }
                if (valid)
                {
                    const char *replacement = wassup_emoji_lookup(shortcode);
                    if (replacement && replacement[0])
                    {
                        size_t rlen = strlen(replacement);
                        memcpy(dst, replacement, rlen);
                        dst += rlen;
                        src = end + 1;
                        continue;
                    }
                }
            }
        }
        *dst++ = *src++;
    }
    *dst = '\0';
    return result;
}

int
wassup_emoji_count(void)
{
    return wassup_emoji_total;
}

static int
wassup_emoji_name_cmp(const void *a, const void *b)
{
    const struct wassup_emoji_entry *ea =
        *(struct wassup_emoji_entry * const *)a;
    const struct wassup_emoji_entry *eb =
        *(struct wassup_emoji_entry * const *)b;

    return strcmp(ea->name, eb->name);
}

void
wassup_emoji_foreach(wassup_emoji_each_cb cb, void *data)
{
    struct wassup_emoji_entry **all;
    struct wassup_emoji_entry *entry;
    size_t count = 0, i;
    int bucket;

    if (!cb || wassup_emoji_total == 0)
        return;
    all = malloc((size_t)wassup_emoji_total * sizeof(*all));
    if (!all)
        return;
    for (bucket = 0; bucket < WASSUP_EMOJI_BUCKETS; bucket++)
    {
        for (entry = wassup_emoji_buckets[bucket]; entry; entry = entry->next)
        {
            if (count < (size_t)wassup_emoji_total)
                all[count++] = entry;
        }
    }
    qsort(all, count, sizeof(*all), &wassup_emoji_name_cmp);
    for (i = 0; i < count; i++)
        cb(all[i]->name, all[i]->unicode, data);
    free(all);
}

void
wassup_emoji_completion(struct t_gui_completion *completion)
{
    struct wassup_emoji_entry *entry;
    int i;

    if (!completion)
        return;
    for (i = 0; i < WASSUP_EMOJI_BUCKETS; i++)
    {
        for (entry = wassup_emoji_buckets[i]; entry; entry = entry->next)
        {
            size_t len = strlen(entry->name) + 3;
            char *shortcode = malloc(len);

            if (!shortcode)
                continue;
            snprintf(shortcode, len, ":%s:", entry->name);
            weechat_completion_list_add(completion, shortcode, 0,
                                        WEECHAT_LIST_POS_SORT);
            free(shortcode);
        }
    }
}
