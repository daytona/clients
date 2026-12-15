**`daytona image build` ignore file** — the ignore file
(`<Dockerfile>.dockerignore` or `.dockerignore`) is now read only when it
resolves to a regular file inside the build context, as the SDKs read it. A
symbolic link that resolves outside the context, directly or through a linked
directory, fails the build with a usage error (exit 2) before the file is read
or anything is uploaded.
