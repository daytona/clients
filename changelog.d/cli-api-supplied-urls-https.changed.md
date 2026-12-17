**CLI: https for API-supplied URLs** — a region's API URL, a sandbox's toolbox
proxy URL, a signed `sandbox cp` file URL and a build-context upload URL must
use https. Plain http is accepted for `localhost`, `127.0.0.1` and `[::1]`,
and for any host when the configured API URL itself uses plain http. Any other
URL fails the command (exit 1) before a request is sent to it; the error names
the kind of URL, not the URL or a credential.
