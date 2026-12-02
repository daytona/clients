**`download_file()` refuses a local directory up front** — a `local_path` /
`localPath` that is a directory, or a symbolic link to one, is now a
`BadRequestError` before any request: `local_path must not be a directory`
(Python) / `localPath must not be a directory` (TypeScript, Go). Before, a
directory cost the whole download, then the final rename failed with an error
naming the temporary `.daytona-dl-…` file; a link to a directory was replaced
by the downloaded file, which TypeScript and Go gave the directory's permission
bits. A link to a file is still replaced by the downloaded file, which now
takes the target's permissions in Python too (it got `0600`), as in TypeScript
and Go. A cancelled download is still reported as cancelled first. Python,
TypeScript and Go.
