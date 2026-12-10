#include <ctype.h>
#include <dirent.h>
#include <limits.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#include <weechat/weechat-plugin.h>

#include "weewassup.h"
#include "wassup_preview.h"

enum
{
    WASSUP_PREVIEW_COLUMNS = 40,
    WASSUP_PREVIEW_MAX_ROWS = 20,
    WASSUP_VIDEO_MAX_WIDTH = 640,
    WASSUP_VIDEO_TIMEOUT_MS = 20000
};

#define WASSUP_VIDEO_SUFFIX ".frame"

struct t_preview_job
{
    char *buffer_name;
    char *cmd;
    struct t_preview_job *next;
};

struct t_video_job
{
    struct t_hook *hook;
    char *video;
    char *thumb;
    char *buffer_name;
    struct t_video_job *next;
};

static struct t_preview_job *wassup_preview_head = NULL;
static struct t_preview_job *wassup_preview_tail = NULL;
static struct t_hook *wassup_preview_timer = NULL;
static struct t_video_job *wassup_video_jobs = NULL;

static int wassup_preview_timer_cb(const void *pointer, void *data,
                                   int remaining_calls);
static void wassup_preview_queue(struct t_gui_buffer *buffer, const char *path);

static int
wassup_is_image_mime(const char *mime)
{
    return mime && strncmp(mime, "image/", 6) == 0;
}

static int
wassup_is_video_mime(const char *mime)
{
    return mime && strncmp(mime, "video/", 6) == 0;
}

static int
wassup_is_image_path(const char *path)
{
    const char *dot;
    char ext[16];
    size_t n = 0;
    const char *p;

    if (!path)
        return 0;
    dot = strrchr(path, '.');
    if (!dot || !dot[1])
        return 0;
    for (p = dot; *p && n + 1 < sizeof(ext); p++)
        ext[n++] = (char)tolower((unsigned char)*p);
    ext[n] = '\0';
    return (strcmp(ext, ".jpg") == 0 || strcmp(ext, ".jpeg") == 0 ||
            strcmp(ext, ".png") == 0 || strcmp(ext, ".gif") == 0 ||
            strcmp(ext, ".webp") == 0 || strcmp(ext, ".bmp") == 0 ||
            strcmp(ext, ".heic") == 0 || strcmp(ext, ".heif") == 0);
}

static int
wassup_is_video_path(const char *path)
{
    const char *dot;
    char ext[16];
    size_t n = 0;
    const char *p;

    if (!path)
        return 0;
    dot = strrchr(path, '.');
    if (!dot || !dot[1])
        return 0;
    for (p = dot; *p && n + 1 < sizeof(ext); p++)
        ext[n++] = (char)tolower((unsigned char)*p);
    ext[n] = '\0';
    return (strcmp(ext, ".mp4") == 0 || strcmp(ext, ".mkv") == 0 ||
            strcmp(ext, ".mov") == 0 || strcmp(ext, ".webm") == 0 ||
            strcmp(ext, ".3gp") == 0 || strcmp(ext, ".avi") == 0);
}

static int
wassup_icat_command_registered(void)
{
    struct t_infolist *il;
    int found;

    il = weechat_infolist_get("hook", NULL, "command,icat");
    if (!il)
        return 0;
    found = (weechat_infolist_next(il) != 0);
    weechat_infolist_free(il);
    return found;
}

static int
wassup_icat_available(struct t_gui_buffer *buffer)
{
    static int confirmed;
    static int warned;

    if (confirmed)
        return 1;
    if (!wassup_icat_command_registered())
    {
        if (!warned && weechat_config_boolean(wassup_config.look_icat_enabled))
        {
            warned = 1;
            weechat_printf(buffer,
                           "%sweewassup: look.icat_enabled is on but /icat "
                           "is not available — load icat.py "
                           "(make install-icat, then /script load icat.py)",
                           weechat_prefix("error"));
        }
        return 0;
    }
    confirmed = 1;
    return 1;
}

/* PNG / JPEG pixel size for /icat -columns/-rows. */
static void
wassup_read_image_dimensions(const char *path, unsigned int *out_w,
                             unsigned int *out_h)
{
    FILE *fp;
    unsigned char hdr[24];
    size_t n;

    *out_w = 0;
    *out_h = 0;
    if (!path)
        return;
    fp = fopen(path, "rb");
    if (!fp)
        return;
    n = fread(hdr, 1, sizeof(hdr), fp);
    if (n >= 24 && hdr[0] == 0x89 && hdr[1] == 'P' && hdr[2] == 'N' &&
        hdr[3] == 'G')
    {
        *out_w = ((unsigned int)hdr[16] << 24) | ((unsigned int)hdr[17] << 16) |
                 ((unsigned int)hdr[18] << 8) | (unsigned int)hdr[19];
        *out_h = ((unsigned int)hdr[20] << 24) | ((unsigned int)hdr[21] << 16) |
                 ((unsigned int)hdr[22] << 8) | (unsigned int)hdr[23];
        fclose(fp);
        return;
    }
    if (n >= 3 && hdr[0] == 0xFF && hdr[1] == 0xD8 && hdr[2] == 0xFF)
    {
        unsigned char buf[65536];
        size_t total;
        size_t i;

        fseek(fp, 2, SEEK_SET);
        total = fread(buf, 1, sizeof(buf), fp);
        for (i = 0; i + 8 < total; i++)
        {
            if (buf[i] == 0xFF &&
                (buf[i + 1] == 0xC0 || buf[i + 1] == 0xC1 ||
                 buf[i + 1] == 0xC2))
            {
                *out_h = ((unsigned int)buf[i + 5] << 8) |
                         (unsigned int)buf[i + 6];
                *out_w = ((unsigned int)buf[i + 7] << 8) |
                         (unsigned int)buf[i + 8];
                break;
            }
        }
    }
    fclose(fp);
}

static void
wassup_preview_job_free(struct t_preview_job *job)
{
    if (!job)
        return;
    free(job->buffer_name);
    free(job->cmd);
    free(job);
}

static void
wassup_video_job_free(struct t_video_job *job)
{
    if (!job)
        return;
    free(job->video);
    free(job->thumb);
    free(job->buffer_name);
    free(job);
}

static int
wassup_preview_timer_cb(const void *pointer, void *data, int remaining_calls)
{
    struct t_preview_job *job;
    struct t_gui_buffer *buffer;

    (void)pointer;
    (void)data;
    (void)remaining_calls;

    job = wassup_preview_head;
    if (!job)
    {
        if (wassup_preview_timer)
        {
            weechat_unhook(wassup_preview_timer);
            wassup_preview_timer = NULL;
        }
        return WEECHAT_RC_OK;
    }
    wassup_preview_head = job->next;
    if (!wassup_preview_head)
        wassup_preview_tail = NULL;

    buffer = job->buffer_name ? weechat_buffer_search("==", job->buffer_name)
                              : NULL;
    if (buffer && wassup_is_chat_buffer(buffer) && job->cmd && job->cmd[0])
        weechat_command(buffer, job->cmd);

    wassup_preview_job_free(job);

    if (!wassup_preview_head && wassup_preview_timer)
    {
        weechat_unhook(wassup_preview_timer);
        wassup_preview_timer = NULL;
    }
    return WEECHAT_RC_OK;
}

static void
wassup_preview_ensure_timer(void)
{
    if (wassup_preview_timer || !wassup_preview_head)
        return;
    wassup_preview_timer = weechat_hook_timer(50, 0, 0,
                                              &wassup_preview_timer_cb,
                                              NULL, NULL);
}

static void
wassup_preview_queue(struct t_gui_buffer *buffer, const char *path)
{
    char abs_path[PATH_MAX];
    char safe[PATH_MAX];
    char command[PATH_MAX + 128];
    const char *use_path;
    const char *full_name;
    unsigned int pw, ph, cols, rows;
    size_t i, j;
    struct stat st;
    struct t_preview_job *job;

    if (!buffer || !path || !path[0])
        return;
    if (!weechat_config_boolean(wassup_config.look_icat_enabled))
        return;
    if (!wassup_icat_available(buffer))
        return;

    use_path = realpath(path, abs_path) ? abs_path : path;
    if (stat(use_path, &st) != 0 || !S_ISREG(st.st_mode))
        return;

    j = 0;
    for (i = 0; use_path[i] && j + 1 < sizeof(safe); i++)
    {
        if (use_path[i] == '"' || use_path[i] == '\n' || use_path[i] == '\r')
            continue;
        safe[j++] = use_path[i];
    }
    safe[j] = '\0';
    if (!safe[0])
        return;

    wassup_read_image_dimensions(safe, &pw, &ph);
    cols = WASSUP_PREVIEW_COLUMNS;
    if (pw == 0 || ph == 0)
        rows = 10;
    else
    {
        rows = (unsigned int)(((double)cols * (double)ph / (double)pw) + 0.5);
        if (rows < 1)
            rows = 1;
        if (rows > WASSUP_PREVIEW_MAX_ROWS)
            rows = WASSUP_PREVIEW_MAX_ROWS;
    }
    snprintf(command, sizeof(command),
             "/icat -print_immediately -quiet -columns %u -rows %u %s",
             cols, rows, safe);

    full_name = weechat_buffer_get_string(buffer, "full_name");
    if (!full_name || !full_name[0])
        return;

    job = calloc(1, sizeof(*job));
    if (!job)
        return;
    job->buffer_name = strdup(full_name);
    job->cmd = strdup(command);
    if (!job->buffer_name || !job->cmd)
    {
        wassup_preview_job_free(job);
        return;
    }
    if (wassup_preview_tail)
        wassup_preview_tail->next = job;
    else
        wassup_preview_head = job;
    wassup_preview_tail = job;
    wassup_preview_ensure_timer();
}

static int
wassup_is_webp_path(const char *path)
{
    const char *dot;
    char ext[16];
    size_t n = 0;
    const char *p;

    if (!path)
        return 0;
    dot = strrchr(path, '.');
    if (!dot || !dot[1])
        return 0;
    for (p = dot; *p && n + 1 < sizeof(ext); p++)
        ext[n++] = (char)tolower((unsigned char)*p);
    ext[n] = '\0';
    return strcmp(ext, ".webp") == 0;
}

/* Animated WebP files carry an ANIM chunk; still stickers preview directly. */
static int
wassup_webp_is_animated(const char *path)
{
    unsigned char buf[4096];
    FILE *fp;
    size_t n, i;

    if (!path)
        return 0;
    fp = fopen(path, "rb");
    if (!fp)
        return 0;
    n = fread(buf, 1, sizeof(buf), fp);
    fclose(fp);
    if (n < 21)
        return 0;
    for (i = 0; i + 4 <= n; i++)
    {
        if (memcmp(buf + i, "ANIM", 4) == 0)
            return 1;
    }
    return 0;
}

static int
wassup_video_thumb_path(const char *video, char *out, size_t out_size)
{
    struct stat st;
    int n;

    if (!video || !video[0] || !out || out_size == 0)
        return 0;
    if (stat(video, &st) != 0 || !S_ISREG(st.st_mode) || st.st_size <= 0)
        return 0;
    n = snprintf(out, out_size, "%s" WASSUP_VIDEO_SUFFIX "-%lld-%lld.png",
                 video, (long long)st.st_mtime, (long long)st.st_size);
    return (n > 0 && (size_t)n < out_size);
}

static int
wassup_video_thumb_ready(const char *thumb, const char *video)
{
    struct stat ts, vs;

    if (!thumb || !thumb[0])
        return 0;
    if (stat(thumb, &ts) != 0 || !S_ISREG(ts.st_mode) || ts.st_size <= 0)
        return 0;
    if (video && stat(video, &vs) == 0 && ts.st_mtime < vs.st_mtime)
        return 0;
    return 1;
}

static void
wassup_video_thumb_prune(const char *video, const char *keep)
{
    char dir[PATH_MAX];
    char prefix[PATH_MAX];
    const char *slash;
    const char *keep_base;
    size_t dlen, plen;
    DIR *dp;
    struct dirent *de;

    if (!video || !keep)
        return;
    slash = strrchr(video, '/');
    if (!slash || slash == video)
        return;
    keep_base = strrchr(keep, '/');
    keep_base = keep_base ? keep_base + 1 : keep;
    dlen = (size_t)(slash - video);
    if (dlen + 1 >= sizeof(dir))
        return;
    memcpy(dir, video, dlen);
    dir[dlen] = '\0';
    snprintf(prefix, sizeof(prefix), "%s" WASSUP_VIDEO_SUFFIX, slash + 1);
    plen = strlen(prefix);
    if (plen == 0)
        return;

    dp = opendir(dir);
    if (!dp)
        return;
    while ((de = readdir(dp)) != NULL)
    {
        char full[PATH_MAX * 2];
        int n;

        if (strncmp(de->d_name, prefix, plen) != 0)
            continue;
        if (strcmp(de->d_name, keep_base) == 0)
            continue;
        n = snprintf(full, sizeof(full), "%s/%s", dir, de->d_name);
        if (n < 0 || (size_t)n >= sizeof(full))
            continue;
        unlink(full);
    }
    closedir(dp);
}

static int
wassup_ffmpeg_available(void)
{
    static int cached = -1;
    const char *env;
    char *paths, *p, *next;
    char cand[PATH_MAX];
    struct stat st;

    if (cached >= 0)
        return cached;
    cached = 0;
    env = getenv("PATH");
    if (!env || !env[0])
        return 0;
    paths = strdup(env);
    if (!paths)
        return 0;
    for (p = paths; p; p = next)
    {
        next = strchr(p, ':');
        if (next)
            *next++ = '\0';
        if (!p[0])
            snprintf(cand, sizeof(cand), "./ffmpeg");
        else
            snprintf(cand, sizeof(cand), "%s/ffmpeg", p);
        if (stat(cand, &st) == 0 && S_ISREG(st.st_mode) &&
            access(cand, X_OK) == 0)
        {
            cached = 1;
            break;
        }
        if (!next)
            break;
    }
    free(paths);
    return cached;
}

static void
wassup_video_job_unlink(struct t_video_job *job)
{
    struct t_video_job **link;

    for (link = &wassup_video_jobs; *link; link = &(*link)->next)
    {
        if (*link == job)
        {
            *link = job->next;
            return;
        }
    }
}

static int
wassup_video_thumb_done(const void *pointer, void *data, const char *command,
                        int return_code, const char *out, const char *err)
{
    struct t_video_job *job = (struct t_video_job *)pointer;
    struct t_gui_buffer *buffer;
    int ok;

    (void)data;
    (void)command;
    (void)out;
    (void)err;

    if (!job || return_code == WEECHAT_HOOK_PROCESS_RUNNING)
        return WEECHAT_RC_OK;

    job->hook = NULL;
    wassup_video_job_unlink(job);

    buffer = job->buffer_name ? weechat_buffer_search("==", job->buffer_name)
                              : NULL;
    ok = (return_code == 0 &&
          wassup_video_thumb_ready(job->thumb, job->video));
    if (!ok && job->thumb)
        unlink(job->thumb);
    if (ok && buffer && wassup_is_chat_buffer(buffer))
        wassup_preview_queue(buffer, job->thumb);
    else if (return_code != 0 && buffer && wassup_is_chat_buffer(buffer))
        weechat_printf(buffer,
                       "%sweewassup: video thumbnail failed (ffmpeg)",
                       weechat_prefix("error"));

    wassup_video_job_free(job);
    return WEECHAT_RC_OK;
}

static void
wassup_video_thumb_start(struct t_gui_buffer *buffer, const char *video,
                         const char *thumb)
{
    struct t_video_job *job;
    struct t_hashtable *options;
    const char *full_name;
    char scale[64];

    full_name = weechat_buffer_get_string(buffer, "full_name");
    if (!full_name || !full_name[0])
        return;

    job = calloc(1, sizeof(*job));
    if (!job)
        return;
    job->video = strdup(video);
    job->thumb = strdup(thumb);
    job->buffer_name = strdup(full_name);
    if (!job->video || !job->thumb || !job->buffer_name)
    {
        wassup_video_job_free(job);
        return;
    }

    options = weechat_hashtable_new(24, WEECHAT_HASHTABLE_STRING,
                                    WEECHAT_HASHTABLE_STRING, NULL, NULL);
    if (!options)
    {
        wassup_video_job_free(job);
        return;
    }
    snprintf(scale, sizeof(scale), "scale=%d:-1", WASSUP_VIDEO_MAX_WIDTH);
    weechat_hashtable_set(options, "arg1", "-y");
    weechat_hashtable_set(options, "arg2", "-loglevel");
    weechat_hashtable_set(options, "arg3", "error");
    weechat_hashtable_set(options, "arg4", "-i");
    weechat_hashtable_set(options, "arg5", video);
    weechat_hashtable_set(options, "arg6", "-frames:v");
    weechat_hashtable_set(options, "arg7", "1");
    weechat_hashtable_set(options, "arg8", "-vf");
    weechat_hashtable_set(options, "arg9", scale);
    weechat_hashtable_set(options, "arg10", thumb);

    job->hook = weechat_hook_process_hashtable(
        "ffmpeg", options, WASSUP_VIDEO_TIMEOUT_MS,
        &wassup_video_thumb_done, job, NULL);
    weechat_hashtable_free(options);
    if (!job->hook)
    {
        wassup_video_job_free(job);
        return;
    }
    job->next = wassup_video_jobs;
    wassup_video_jobs = job;
}

int
wassup_preview_pending(struct t_gui_buffer *buffer)
{
    const char *name = weechat_buffer_get_string(buffer, "full_name");
    struct t_preview_job *preview;
    struct t_video_job *video;

    if (!name)
        return 0;
    for (preview = wassup_preview_head; preview; preview = preview->next)
        if (strcmp(preview->buffer_name, name) == 0)
            return 1;
    for (video = wassup_video_jobs; video; video = video->next)
        if (strcmp(video->buffer_name, name) == 0)
            return 1;
    return 0;
}

void
wassup_preview_local_file(struct t_gui_buffer *buffer, const char *path,
                          const char *mime)
{
    char thumb[PATH_MAX];
    struct stat st;

    if (!buffer || !path || !path[0])
        return;
    if (!weechat_config_boolean(wassup_config.look_icat_enabled))
        return;
    if (stat(path, &st) != 0 || !S_ISREG(st.st_mode))
        return;

    if (wassup_is_video_mime(mime) || wassup_is_video_path(path) ||
        (wassup_is_webp_path(path) && wassup_webp_is_animated(path)))
    {
        if (!wassup_ffmpeg_available())
        {
            static int warned;
            if (!warned)
            {
                warned = 1;
                weechat_printf(buffer,
                               "%sweewassup: video preview needs ffmpeg in "
                               "PATH — skipping video thumbnails",
                               weechat_prefix("error"));
            }
            return;
        }
        if (!wassup_video_thumb_path(path, thumb, sizeof(thumb)))
            return;
        if (wassup_video_thumb_ready(thumb, path))
        {
            wassup_video_thumb_prune(path, thumb);
            wassup_preview_queue(buffer, thumb);
            return;
        }
        wassup_video_thumb_start(buffer, path, thumb);
        return;
    }

    if (wassup_is_image_mime(mime) || wassup_is_image_path(path))
    {
        wassup_preview_queue(buffer, path);
    }
}

char *
wassup_file_tag(const char *path)
{
    static const char prefix[] = "weeslack_file_";
    char abs_path[PATH_MAX];
    const char *use_path;
    char *tag;
    size_t len, offset, i;

    if (!path || !path[0])
        return NULL;
    use_path = realpath(path, abs_path) ? abs_path : path;
    if (use_path[0] != '/')
        return NULL;
    len = strlen(use_path);
    if (len > 4096)
        return NULL;
    offset = sizeof(prefix) - 1;
    tag = calloc(offset + len * 2 + 1, 1);
    if (!tag)
        return NULL;
    memcpy(tag, prefix, offset);
    for (i = 0; i < len; i++)
    {
        unsigned char c = (unsigned char)use_path[i];
        tag[offset + i * 2] = "0123456789abcdef"[c >> 4];
        tag[offset + i * 2 + 1] = "0123456789abcdef"[c & 15];
    }
    return tag;
}

static char *
wassup_video_from_thumb_path(const char *path)
{
    const char *p, *last = NULL;
    char *video;
    size_t vlen;
    struct stat st;

    if (!path || path[0] != '/')
        return NULL;
    for (p = strstr(path, WASSUP_VIDEO_SUFFIX); p;
         p = strstr(p + 1, WASSUP_VIDEO_SUFFIX))
        last = p;
    if (!last)
        return NULL;
    if (strcmp(last, WASSUP_VIDEO_SUFFIX ".png") != 0)
    {
        const char *q = last + strlen(WASSUP_VIDEO_SUFFIX "-");

        if (*q < '0' || *q > '9')
            return NULL;
        while (*q >= '0' && *q <= '9')
            q++;
        if (*q != '-')
            return NULL;
        q++;
        if (*q < '0' || *q > '9')
            return NULL;
        while (*q >= '0' && *q <= '9')
            q++;
        if (strcmp(q, ".png") != 0)
            return NULL;
    }
    vlen = (size_t)(last - path);
    if (vlen == 0)
        return NULL;
    video = malloc(vlen + 1);
    if (!video)
        return NULL;
    memcpy(video, path, vlen);
    video[vlen] = '\0';
    if (stat(video, &st) != 0 || !S_ISREG(st.st_mode))
    {
        free(video);
        return NULL;
    }
    return video;
}

static int
wassup_open_file_done(const void *pointer, void *data, const char *command,
                      int return_code, const char *out, const char *err)
{
    (void)pointer;
    (void)data;
    (void)command;
    (void)out;
    (void)err;
    if (return_code == WEECHAT_HOOK_PROCESS_ERROR || return_code > 0)
        weechat_printf(NULL, "%sweewassup: xdg-open failed (%d)",
                       weechat_prefix("error"), return_code);
    return WEECHAT_RC_OK;
}

int
wassup_open_file_from_tags(struct t_gui_buffer *buffer, const char *tags)
{
    static const char prefixes[][16] = {"weeslack_file_", "wassup_file_"};
    const char *entry = tags;

    if (!tags)
        return 0;
    while (*entry)
    {
        size_t len = strcspn(entry, ",");
        size_t pi;

        for (pi = 0; pi < sizeof(prefixes) / sizeof(prefixes[0]); pi++)
        {
            size_t prefix_len = strlen(prefixes[pi]);

            if (len > prefix_len &&
                strncmp(entry, prefixes[pi], prefix_len) == 0)
            {
                size_t bytes = (len - prefix_len) / 2;
                char *path;
                char *video;
                struct stat st;
                struct t_hashtable *options;
                struct t_hook *hook;

                if ((len - prefix_len) % 2 || bytes > 4096)
                    return 1;
                path = calloc(bytes + 1, 1);
                if (!path)
                    return 1;
                {
                    size_t i;
                    for (i = 0; i < bytes; i++)
                    {
                        unsigned char value = 0;
                        size_t digit;
                        for (digit = 0; digit < 2; digit++)
                        {
                            char c = entry[prefix_len + i * 2 + digit];
                            int n = (c >= '0' && c <= '9') ? c - '0' :
                                    (c >= 'a' && c <= 'f') ? c - 'a' + 10 :
                                    -1;
                            if (n < 0)
                            {
                                free(path);
                                return 1;
                            }
                            value = (unsigned char)(value * 16 + n);
                        }
                        if (!value)
                        {
                            free(path);
                            return 1;
                        }
                        path[i] = (char)value;
                    }
                }
                video = wassup_video_from_thumb_path(path);
                if (video)
                {
                    free(path);
                    path = video;
                }
                if (path[0] != '/' || stat(path, &st) != 0 ||
                    !S_ISREG(st.st_mode))
                {
                    weechat_printf(buffer,
                                   "%sweewassup: attachment file is unavailable",
                                   weechat_prefix("error"));
                    free(path);
                    return 1;
                }
                options = weechat_hashtable_new(
                    8, WEECHAT_HASHTABLE_STRING, WEECHAT_HASHTABLE_STRING,
                    NULL, NULL);
                if (!options)
                {
                    free(path);
                    return 1;
                }
                /* Explicit argv keeps spaces and shell characters literal. */
                weechat_hashtable_set(options, "arg1", path);
                hook = weechat_hook_process_hashtable(
                    "xdg-open", options, 30000, &wassup_open_file_done,
                    NULL, NULL);
                weechat_hashtable_free(options);
                free(path);
                if (!hook)
                    weechat_printf(buffer,
                                   "%sweewassup: could not start xdg-open",
                                   weechat_prefix("error"));
                return 1;
            }
        }
        entry += len;
        if (*entry == ',')
            entry++;
    }
    return 0;
}

void
wassup_preview_init(void)
{
}

void
wassup_preview_shutdown(void)
{
    struct t_preview_job *job, *next_job;
    struct t_video_job *video, *next_video;

    if (wassup_preview_timer)
    {
        weechat_unhook(wassup_preview_timer);
        wassup_preview_timer = NULL;
    }
    for (job = wassup_preview_head; job; job = next_job)
    {
        next_job = job->next;
        wassup_preview_job_free(job);
    }
    wassup_preview_head = wassup_preview_tail = NULL;

    for (video = wassup_video_jobs; video; video = next_video)
    {
        next_video = video->next;
        if (video->hook)
            weechat_unhook(video->hook);
        wassup_video_job_free(video);
    }
    wassup_video_jobs = NULL;
}
