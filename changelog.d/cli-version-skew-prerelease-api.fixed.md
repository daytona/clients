**CLI: no version-skew warning against a pre-release API** — `daytona version`
no longer warns that a stable CLI and an API reporting a pre-release version
(such as `2.0.0-alpha.6`) differ by more than one minor version; a pre-release
API version is checked by major only. The installers run `daytona version`, so
every fresh install printed the warning.
