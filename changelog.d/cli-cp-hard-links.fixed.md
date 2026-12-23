**CLI `sandbox cp -r` hard links** — a hard link entry is extracted only when
its target is a file the same download wrote, checked by file identity
(device and inode; on Windows, volume and file index), also where the link is
written as a copy. A hard link to a file the destination already held fails
the copy. Hard links between files of the same archive work as before.
