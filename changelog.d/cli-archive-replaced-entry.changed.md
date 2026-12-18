**CLI directory archives check each file they read** — `daytona image build`
(directory context) and `daytona sandbox cp -r` (upload) open each file
without following a symbolic link or blocking on a FIFO, and archive it only
when it is still the file the directory walk listed (same device and inode),
as the SDKs do for `ImageBuilder` local files. A file replaced, removed or
turned into a link or FIFO while the directory is archived fails the command
with `<path> changed while the directory was being archived` instead of
archiving what is there now. A file's archived size is its size when opened,
so a file that grew in place before it was read no longer fails with
`archive/tar: write too long`.
