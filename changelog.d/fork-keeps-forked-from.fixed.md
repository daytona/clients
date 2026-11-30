**Fork handles keep `forked_from`** — a fork handle's `forked_from` /
`forkedFrom` / `ForkedFrom` is no longer cleared by a later read that omits
the field or sends it as null (a wait's read, `refresh_data()` /
`refreshData()` / `Refresh`). A read that names a source still replaces it.
No request is added.
