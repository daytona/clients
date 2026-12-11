**The CLI never follows an HTTP redirect** — like the SDKs, a 3xx answer to
an API request, a toolbox request, a `sandbox cp` transfer or a login request
(OIDC discovery, the device-authorization endpoint of
`login --device` and the token endpoint) fails with
`HTTP <status>: unexpected redirect (the CLI does not follow redirects)`
(exit 1, source `CLI`), its body is not read and its `Location` is never
requested. API, toolbox and `sandbox cp` requests followed redirects before,
as did OIDC discovery; a redirected build-context part upload now reports the
redirect instead of an expired upload URL.
