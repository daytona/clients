**Create Linux sandboxes with a desktop** — `create()` and `create_from_build()`
/ `createFromBuild()` take `desktop` (Go `CreateOptions.Desktop`): XFCE or
GNOME at 1024x768, 1280x720 or 1920x1080, and `{}` gives XFCE at 1280x720.
`sandbox.desktop` (Go `SandboxInfo.Desktop`) reports the settings a sandbox
was created with, including those a restored or forked sandbox took from its
source, from every response that reports them (sandbox details always do);
computer-use `display.info()` reports the live display size. Desktop creates
are available only where the deployment enables them; elsewhere the create
raises `FeatureNotEnabledError` (Go `ErrFeatureNotEnabled`).
