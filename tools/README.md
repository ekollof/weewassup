# Vendored icat.py

`icat.py` is the Kitty/Sixel/cells image preview script used by
`weeslack-c` for `/icat` previews. This copy is taken from the working
`weechat-icat` setup on this machine, which is itself a patched
[xepher](https://github.com/ekollof/xepher) vendoring of
[trygveaa/weechat-icat](https://github.com/trygveaa/weechat-icat).

It is MIT licensed, Copyright 2023 Trygve Aaberge. Keep the header intact.

The local patch adds the clickable line tag
`weeslack_file_<hex(realpath)>` to every printed preview row. `weewassup`
deliberately uses the same tag so one patched `icat.py` works for both
plugins; the plugin's mouse handler hex-decodes it and runs `xdg-open`.

Install only if you do not already have a working `/icat`:

```sh
make install-icat
```

or manually:

```sh
install -Dm644 tools/icat.py \
  ~/.local/share/weechat/python/autoload/icat.py
```

Requires WeeChat's Python plugin. Video previews additionally need `ffmpeg`
in `PATH`; image previews need `PIL` or `chafa` depending on the backend
chosen by `icat.py`.
