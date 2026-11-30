**Python events hub keeps each client's request timeout** — API-key clients
with different `request_timeout` values now get separate shared events hubs,
and each hub's API transport uses the attaching client's `request_timeout`, as
in TypeScript. API-key clients used to share one hub, and every hub's
transport used the 60-second default.
