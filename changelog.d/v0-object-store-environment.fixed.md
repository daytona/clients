**`.v0` image builds no longer empty the process environment** — Python's
`daytona.v0` built the object store for a build context by clearing all of
`os.environ` and restoring it afterwards, with no lock: two image builds at
once (a sandbox or snapshot created from an `Image` with local files) could
leave the process with no environment variables, and every other thread saw
none while a build ran. The bundle now builds the store without touching
`os.environ` unless an `AWS_*` variable that would change the store is set
(such as `AWS_SKIP_SIGNATURE` or `AWS_ENDPOINT_URL_S3`); only those are
hidden while the store is built, under one lock for the process, and put back
afterwards. Credentials, region and endpoint variables stay visible: the
explicit build credentials override them. Because the rest of the environment
stays visible too, the build-context upload now goes through the process's
HTTP(S) proxy (`HTTP_PROXY` / `HTTPS_PROXY`, honouring `NO_PROXY`), as the
0.x client's API requests already did; before, it always connected directly.
