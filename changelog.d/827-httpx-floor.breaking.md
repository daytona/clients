**Python needs `httpx` 0.25.1 and `httpcore` 1.0.9 or later** — up from
`httpx` 0.24, because older `httpx` releases cannot use `httpcore` 1.x. With
older `httpcore` releases a build-log stream whose cleanup hangs can keep
holding its connection, the import fails on Python 3.14, and `h11` (the
HTTP/1.1 parser) can stay on a release with a known advisory.
