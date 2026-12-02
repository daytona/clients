**`download_file()` refuses a local directory up front** — a `local_path` /
`localPath` that is a directory, or a symbolic link to one, is now a
`BadRequestError` (400, `BAD_REQUEST`, source `SDK`) before any request:
`local_path must not be a directory` (Python) / `localPath must not be a
directory` (TypeScript, Go). Before, a directory cost the whole download, then
the final rename failed with the file system's own error naming the temporary
`.daytona-dl-…` file (Python `IsADirectoryError` / `OSError`, TypeScript
`EISDIR`, Go a wrapped rename error); code that caught that error catches
`BadRequestError` (Go `ErrBadRequest`) instead. A link to a directory used to
be replaced by the downloaded file, which TypeScript and Go gave the
directory's permission bits. Any other link is still replaced by the
downloaded file: a link to a file now gives it the target's permissions in
Python too (it got `0600`), as in TypeScript and Go, and a link that does not
resolve (dangling, a loop, a target behind a directory the user cannot read,
a path through a file) gives it the mode of a new file. Before, Python
replaced every such link with a `0600` file; TypeScript replaced a dangling
link (`0666` minus the umask, `0644` under the usual `022`) and refused the others with the file system's error (`ELOOP`,
`EACCES`, `ENOTDIR`) before any request; Go replaced a dangling link (`0600`)
and refused the others with a wrapped file system error only after the whole
download. A cancelled download is still reported as cancelled first. Python,
TypeScript and Go.
