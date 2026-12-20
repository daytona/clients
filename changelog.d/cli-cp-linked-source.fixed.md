**CLI `sandbox cp -r` copies a linked source directory** — an upload whose
source is a symbolic link to a directory (`daytona sandbox cp -r ./link
<id>:/dst`) now copies the content of the directory it points to, as the
`./link/` form already did, instead of reporting success with an empty
destination. Only the source link itself is followed; links inside the
directory are still copied as links.
