**CLI configuration directory** — a relative `XDG_CONFIG_HOME` is ignored, as
the XDG Base Directory Specification asks, so the configuration directory
falls back to `~/.config/daytona` instead of a directory under the current
working directory. A relative `DAYTONA_CONFIG_DIR` still names a directory
under the working directory.
