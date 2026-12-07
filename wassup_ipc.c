#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <unistd.h>

#include <json-c/json.h>
#include <weechat/weechat-plugin.h>

#include "weewassup.h"

enum
{
    WASSUP_IPC_READ_CHUNK = 65536,
    WASSUP_IPC_MAX_LINE = 16 * 1024 * 1024
};

static int wassup_ipc_fd = -1;
static struct t_hook *wassup_ipc_hook = NULL;
static char *wassup_ipc_rx = NULL;
static size_t wassup_ipc_rx_len = 0;
static size_t wassup_ipc_rx_cap = 0;

static void wassup_ipc_close_internal(int notify);
static int wassup_ipc_read_cb(const void *pointer, void *data, int fd);

int
wassup_ipc_connect(const char *path)
{
    struct sockaddr_un addr;
    int fd;

    if (wassup_ipc_fd >= 0)
        return 0;
    if (!path || !path[0])
        return -1;

    memset(&addr, 0, sizeof(addr));
    addr.sun_family = AF_UNIX;
    if (strlen(path) >= sizeof(addr.sun_path))
    {
        wassup_error("socket path is too long: %s", path);
        return -1;
    }
    snprintf(addr.sun_path, sizeof(addr.sun_path), "%s", path);

    fd = socket(AF_UNIX, SOCK_STREAM | SOCK_CLOEXEC, 0);
    if (fd < 0)
        return -1;
    if (connect(fd, (struct sockaddr *)&addr, sizeof(addr)) != 0)
    {
        close(fd);
        return -1;
    }

    free(wassup_ipc_rx);
    wassup_ipc_rx = NULL;
    wassup_ipc_rx_len = 0;
    wassup_ipc_rx_cap = 0;

    wassup_ipc_fd = fd;
    wassup_ipc_hook = weechat_hook_fd(fd, 1, 0, 0, &wassup_ipc_read_cb, NULL, NULL);
    if (!wassup_ipc_hook)
    {
        wassup_ipc_close_internal(0);
        return -1;
    }
    return 0;
}

static void
wassup_ipc_close_internal(int notify)
{
    if (wassup_ipc_hook)
    {
        weechat_unhook(wassup_ipc_hook);
        wassup_ipc_hook = NULL;
    }
    if (wassup_ipc_fd >= 0)
    {
        close(wassup_ipc_fd);
        wassup_ipc_fd = -1;
    }
    free(wassup_ipc_rx);
    wassup_ipc_rx = NULL;
    wassup_ipc_rx_len = 0;
    wassup_ipc_rx_cap = 0;
    if (notify)
        wassup_daemon_disconnect_notice();
}

void
wassup_ipc_close(void)
{
    wassup_ipc_close_internal(0);
}

int
wassup_ipc_is_connected(void)
{
    return wassup_ipc_fd >= 0;
}

int
wassup_ipc_send_json(struct json_object *obj)
{
    const char *text;
    size_t len, pos = 0;
    static const char nl = '\n';

    if (!obj)
        return -1;

    if (wassup_ipc_fd < 0)
    {
        json_object_put(obj);
        return -1;
    }

    text = json_object_to_json_string_ext(obj, JSON_C_TO_STRING_PLAIN);
    if (!text)
    {
        json_object_put(obj);
        return -1;
    }
    len = strlen(text);

    while (pos < len)
    {
        ssize_t n = send(wassup_ipc_fd, text + pos, len - pos, MSG_NOSIGNAL);
        if (n > 0)
        {
            pos += (size_t)n;
            continue;
        }
        if (n < 0 && errno == EINTR)
            continue;
        json_object_put(obj);
        wassup_ipc_close_internal(1);
        return -1;
    }
    while (send(wassup_ipc_fd, &nl, 1, MSG_NOSIGNAL) < 0)
    {
        if (errno == EINTR)
            continue;
        json_object_put(obj);
        wassup_ipc_close_internal(1);
        return -1;
    }

    json_object_put(obj);
    return 0;
}

static int
wassup_ipc_append(const char *data, size_t len)
{
    if (wassup_ipc_rx_len + len > WASSUP_IPC_MAX_LINE)
        return -1;
    if (wassup_ipc_rx_len + len + 1 > wassup_ipc_rx_cap)
    {
        size_t cap = wassup_ipc_rx_cap ? wassup_ipc_rx_cap : 65536;
        char *tmp;
        while (cap < wassup_ipc_rx_len + len + 1)
            cap *= 2;
        tmp = realloc(wassup_ipc_rx, cap);
        if (!tmp)
            return -1;
        wassup_ipc_rx = tmp;
        wassup_ipc_rx_cap = cap;
    }
    memcpy(wassup_ipc_rx + wassup_ipc_rx_len, data, len);
    wassup_ipc_rx_len += len;
    wassup_ipc_rx[wassup_ipc_rx_len] = '\0';
    return 0;
}

static int
wassup_ipc_consume_lines(int fd)
{
    size_t start = 0;

    while (start < wassup_ipc_rx_len)
    {
        char *nl = memchr(wassup_ipc_rx + start, '\n', wassup_ipc_rx_len - start);
        size_t line_len;
        char *line;

        if (!nl)
            break;
        line_len = (size_t)(nl - (wassup_ipc_rx + start));
        line = malloc(line_len + 1);
        if (!line)
            break;
        memcpy(line, wassup_ipc_rx + start, line_len);
        line[line_len] = '\0';
        if (line_len > 0 && line[line_len - 1] == '\r')
            line[line_len - 1] = '\0';
        if (line[0])
            wassup_handle_line(line);
        free(line);
        if (wassup_ipc_fd != fd)
            return -1;
        start += line_len + 1;
    }

    if (start > 0)
    {
        memmove(wassup_ipc_rx, wassup_ipc_rx + start, wassup_ipc_rx_len - start);
        wassup_ipc_rx_len -= start;
        if (wassup_ipc_rx)
            wassup_ipc_rx[wassup_ipc_rx_len] = '\0';
    }
    return 0;
}

static int
wassup_ipc_read_cb(const void *pointer, void *data, int fd)
{
    char chunk[WASSUP_IPC_READ_CHUNK];

    (void)pointer;
    (void)data;

    for (;;)
    {
        ssize_t n = recv(fd, chunk, sizeof(chunk), MSG_DONTWAIT);
        if (n > 0)
        {
            if (wassup_ipc_append(chunk, (size_t)n) != 0)
            {
                wassup_error("weewassupd sent an oversized message; disconnecting");
                wassup_ipc_close_internal(1);
                return WEECHAT_RC_OK;
            }
            if (wassup_ipc_rx_len > 0 && wassup_ipc_consume_lines(fd) != 0)
                return WEECHAT_RC_OK;
            continue;
        }
        if (n == 0)
        {
            wassup_ipc_close_internal(1);
            return WEECHAT_RC_OK;
        }
        if (errno == EINTR)
            continue;
        if (errno == EAGAIN || errno == EWOULDBLOCK)
            break;
        wassup_ipc_close_internal(1);
        return WEECHAT_RC_OK;
    }

    return WEECHAT_RC_OK;
}
