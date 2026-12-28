**Region classes in the CLI** — `daytona region list` adds a CLASSES column
with the sandbox classes a create naming the region can run (`-` when the
region declares none), and `--class <class>` keeps the regions that can run
that class plus those that declare no classes, filtering on the client
(`daytona region list --class gpu`). JSON and YAML output carry the API's
`classes` field.
