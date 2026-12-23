**`.v0` follows no redirects and uses API-supplied URLs only over https** —
with the 0.244.0 bundle, `.v0` (Python and TypeScript) follows no HTTP
redirect on a request that carries the API key or token, including in
browsers: a 3xx answer is an error that names its status. The build log,
toolbox and analytics URLs that the API returns are used only over https;
plain http is accepted for a loopback host or when the API URL itself is
http. A refused URL fails before any request is sent and leaves the sandbox
handle usable.
