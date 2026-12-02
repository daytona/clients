**Python needs `httpx` 0.25.1 and `httpcore` 1.0.3 or later** (was `httpx`
0.24) — with older `httpcore` releases a build-log stream whose cleanup hangs
can keep holding its connection.
