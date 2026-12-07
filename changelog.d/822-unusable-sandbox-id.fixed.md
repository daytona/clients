**A sandbox answer named `.` or `..` is refused** — a get, list or search
answer whose sandbox id is `.` or `..` is now a `BadRequestError` (400,
`BAD_REQUEST`, source `SDK`), as a create or fork answer already was: a handle
with such an id would have sent its lifecycle requests to another path. The
lifecycle calls, waits and `fork()` also refuse a blank, `.` or `..` handle id
before any request. An id no request can carry was already refused, as every
path id is: one with a surrogate code point in Python, or an unpaired UTF-16
surrogate in TypeScript. Python and TypeScript; Go already refused both.
