**Python caps its dependencies below their next major release** — `anyio`
<5, `httpx` <1, `httpcore` <2, `typing-extensions` <5 and `websockets` <18
(`pydantic` <3 and `opentelemetry-api` <2 as before), so a release that may
break the SDK is not installed with it until it has been tested. Every
release published so far is still allowed; an application that later needs
one of those next majors waits for the SDK release that allows it.
