**CLI: no version-skew warning against a pre-release API** — `daytona version`
no longer warns that a stable CLI and an API reporting a pre-release version
(such as `2.0.0-alpha.6`) differ by more than one minor version; a
well-formed SemVer pre-release API version warns only when it is on another
major or more than one minor ahead of the CLI (anything else is compared like
a stable version). The installers run `daytona version`, so a fresh install
against such an API printed the warning.
