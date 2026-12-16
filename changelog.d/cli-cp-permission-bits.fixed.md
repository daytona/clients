**CLI directory copies keep permission bits only** — `daytona sandbox cp -r`
downloads now apply only the permission bits (`0000`–`0777`) recorded for
each extracted file and directory; setuid, setgid and sticky bits are never
set, whatever the archive's mode field holds.
