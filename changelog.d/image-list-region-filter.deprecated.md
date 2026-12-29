**CLI: `image list --region`** — the filter is deprecated and prints one line
on stderr, because the Daytona API will stop returning image regions. Once it
does, the command ends with an error that says to remove `--region`; earlier
2.x releases will print an empty list instead.
