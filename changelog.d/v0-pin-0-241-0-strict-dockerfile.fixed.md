**`.v0`: strict build contexts cover the Dockerfile** — with the 0.241.0
bundle, `Image.from_dockerfile` / `Image.fromDockerfile` in `.v0` with the
strict context option refuses a Dockerfile that resolves outside its own
directory (for example a symbolic link to a file elsewhere) before reading it,
as it already did for `COPY` sources.
