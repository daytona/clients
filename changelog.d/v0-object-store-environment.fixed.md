**`.v0` image builds no longer empty the process environment** — Python's
`daytona.v0` built the object store for a build context by clearing all of
`os.environ` and restoring it afterwards, with no lock: two image builds at
once (a sandbox or snapshot created from an `Image` with local files) could
leave the process with no environment variables, and every other thread saw
none while a build ran. The bundle no longer swaps the environment. The
build's own bucket, endpoint, region and credentials replace the matching
`AWS_*` variables, and other `AWS_*` settings that would change the store
(such as `AWS_SKIP_SIGNATURE` or `AWS_ENDPOINT_URL_S3`) are passed their
default value explicitly, so `os.environ` is only read. The exceptions are
`AWS_SERVER_SIDE_ENCRYPTION`, `AWS_CHECKSUM_ALGORITHM`,
`AWS_COPY_IF_NOT_EXISTS` and settings a later `obstore` release adds, which
have no default value to pass: when one is set, that variable alone is
removed while the store is built, under one lock for the process, and put
back afterwards. Because the rest of the environment stays visible, the
build-context upload now follows the process's proxy settings (`HTTPS_PROXY`
or `ALL_PROXY` for an HTTPS endpoint, `HTTP_PROXY` for an HTTP one, honouring
`NO_PROXY`; the lowercase `https_proxy`, `all_proxy`, `http_proxy` and
`no_proxy` work too), as the 0.x client's API requests already did; before, it
always connected directly.
