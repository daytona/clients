**`daytona image build` ignore file** — the ignore file
(`<Dockerfile>.dockerignore` or `.dockerignore`) is now read only when it
resolves to a regular file inside the build context, as the SDKs read it. A
symbolic link that resolves outside the context (directly, through a linked
directory, or dangling outside it), a link loop, or an ignore file that is not
a regular file (such as a directory) fails the build with a usage error
(exit 2) before the file is read or anything is uploaded. A missing ignore
file, or a link that dangles inside the context, still counts as absent and
the next candidate is used. Other failures to read the ignore file keep their
cause (exit 1).
