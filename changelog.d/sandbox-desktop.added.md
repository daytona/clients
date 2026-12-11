**Create Linux sandboxes with a desktop** — `create()` and `create_from_build()`
/ `createFromBuild()` take `desktop` (Go `CreateOptions.Desktop`): XFCE or
GNOME at 1024x768, 1280x720 or 1920x1080, and `{}` gives XFCE at 1280x720.
In Python and TypeScript the resolution may also be a `ComputerUseResolution`,
as `computer_use.start()` / `computerUse.start()` take; in Go, convert one
with `DesktopResolution(r)`.
The sandbox's limits must be at least 1 core and 2 GiB for XFCE, or 2 cores
and 8 GiB for GNOME; lower limits are refused with `BadRequestError` (Go
`ErrBadRequest`).
`sandbox.desktop` (Go `SandboxInfo.Desktop`) reports the settings a sandbox
was created with, including those a restored or forked sandbox took from its
source, read from sandbox details and list and search items;
computer-use `display.info()` reports the live display size. Desktop creates
are available only where the deployment enables them; elsewhere the create
raises `FeatureNotEnabledError` (Go `ErrFeatureNotEnabled`).
