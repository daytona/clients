**`download_file()` refuses a local directory up front** — a `local_path` /
`localPath` that is a directory is now a `BadRequestError`
(`local_path must not be a directory`) before any request. The whole file was
downloaded first and the final rename then failed with an error naming the
temporary `.daytona-dl-…` file. Python, TypeScript and Go.
