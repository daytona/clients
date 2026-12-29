**CLI: `image list --region`** — the filter is deprecated and prints one line
on stderr (`--quiet` hides it), because the Daytona API will stop returning
image regions. Once it does, the command ends with an error that says to remove
`--region`, unless there are no images to filter; earlier 2.x releases will
print an empty list instead.
