**CLI `sandbox cp -r` downloads keep the mode of existing local
directories** — a recursive download into an existing local tree no longer
changes the permission bits of directories that were already there, at any
depth. Directories the copy creates inside the copied directory still get
the bits recorded in the archive, now set once their content is written, so
a read-only or `0000` directory in the sandbox no longer stops the copy
partway.
