# weewassup - WhatsApp plugin for WeeChat
# C plugin + Go sidecar (whatsmeow)
#
#   make            build plugin and daemon
#   make install    install to ~/.local
#   make clean
#
# Requirements: weechat headers, json-c, pkg-config, Go 1.26+

VERSION = 0.1.0
PLUGIN_NAME = weewassup
PLUGIN_FILE = $(PLUGIN_NAME).so
DAEMON_FILE = daemon/weewassupd

CC ?= gcc
PKG_CFLAGS := $(shell pkg-config --cflags weechat json-c)
PKG_LIBS := $(shell pkg-config --libs weechat json-c)

CFLAGS_COMMON := -std=c11 -D_POSIX_C_SOURCE=200809L -D_DEFAULT_SOURCE \
	-Wall -Wextra -Werror -pedantic -fPIC $(PKG_CFLAGS)

ifeq ($(ASAN),1)
  CFLAGS ?= $(CFLAGS_COMMON) -O1 -g -fno-omit-frame-pointer \
	-fsanitize=address,undefined -fno-sanitize-recover=address,undefined
  LDFLAGS += -fsanitize=address,undefined $(PKG_LIBS)
else
  CFLAGS ?= $(CFLAGS_COMMON) -O2
  LDFLAGS += $(PKG_LIBS)
endif

ifeq ($(shell id -u),0)
  PREFIX ?= /usr/local
  LIBDIR ?= $(PREFIX)/lib/weechat
  BINDIR ?= $(PREFIX)/bin
else
  PREFIX ?= $(HOME)/.local
  LIBDIR ?= $(HOME)/.local/share/weechat/plugins
  BINDIR ?= $(HOME)/.local/bin
endif

ICAT_DIR ?= $(HOME)/.local/share/weechat/python/autoload

SRCS = $(PLUGIN_NAME).c wassup_ipc.c wassup_chat.c wassup_preview.c \
	wassup_picker.c wassup_form.c wassup_emoji.c
OBJS = $(SRCS:.c=.o)

ASAN_LIB := $(shell $(CC) -print-file-name=libasan.so)

all: $(PLUGIN_FILE) $(DAEMON_FILE)

$(PLUGIN_FILE): $(OBJS)
	$(CC) -shared -o $@ $^ $(LDFLAGS)

%.o: %.c $(wildcard *.h)
	$(CC) $(CFLAGS) -c $< -o $@

$(DAEMON_FILE): $(wildcard daemon/*.go) daemon/go.mod daemon/go.sum
	cd daemon && go build -trimpath \
		-ldflags "-s -w -X main.version=$(VERSION)" \
		-o weewassupd .

asan:
	$(MAKE) clean
	$(MAKE) ASAN=1 all

asan-install: asan
	$(MAKE) ASAN=1 install
	@echo "Start WeeChat with libasan preloaded:"
	@echo "  ASAN_OPTIONS=halt_on_error=1:abort_on_error=1:detect_leaks=0 \\"
	@echo "    LD_PRELOAD=\"$(ASAN_LIB)\" weechat"

clean:
	rm -f $(OBJS) $(PLUGIN_FILE) $(DAEMON_FILE)

install: all
	@if pgrep -x weechat >/dev/null 2>&1 && [ "$(FORCE)" != "1" ]; then \
	  echo "error: WeeChat is running. Overwriting a loaded plugin leaves a"; \
	  echo "       deleted mapping and can abort WeeChat on unload."; \
	  echo "       Run /plugin unload weewassup, then make install, then"; \
	  echo "       /plugin load weewassup. Use 'make install FORCE=1' to override."; \
	  exit 1; \
	fi
	install -d $(DESTDIR)$(LIBDIR)
	install -m 755 $(PLUGIN_FILE) $(DESTDIR)$(LIBDIR)/
	install -d $(DESTDIR)$(BINDIR)
	install -m 755 $(DAEMON_FILE) $(DESTDIR)$(BINDIR)/
	@echo "Installed $(LIBDIR)/$(PLUGIN_FILE)"
	@echo "Installed $(BINDIR)/weewassupd"
	@if [ ! -e "$(ICAT_DIR)/icat.py" ]; then \
	  echo "No /icat script found; run 'make install-icat' for image previews."; \
	fi

install-icat:
	install -d $(DESTDIR)$(ICAT_DIR)
	@if [ -e "$(DESTDIR)$(ICAT_DIR)/icat.py" ]; then \
	  echo "$(DESTDIR)$(ICAT_DIR)/icat.py already exists; not overwriting."; \
	else \
	  install -m 644 tools/icat.py "$(DESTDIR)$(ICAT_DIR)/icat.py"; \
	  echo "Installed icat.py; /script load icat.py if WeeChat is running."; \
	fi

uninstall:
	rm -f $(DESTDIR)$(LIBDIR)/$(PLUGIN_FILE)
	rm -f $(DESTDIR)$(BINDIR)/weewassupd

test: all
	./tests/run.sh
	./tests/run_completion.sh

test-completion: all
	./tests/run_completion.sh

.PHONY: all clean install install-icat uninstall asan asan-install test test-completion
