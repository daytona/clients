**CLI directory copies on Windows refuse drive-qualified link targets** —
`daytona sandbox cp -r` downloads now refuse, on Windows, a symbolic or hard
link entry whose target carries a volume name (`C:..`, `D:file`,
`C:dir\file`, also after a leading `.\` or `\`) or any other colon, as they
already refuse absolute and parent-relative targets. When the CLI archives a
local directory (`sandbox cp -r` uploads and `daytona image build` contexts),
a symbolic link with such a target is refused the same way.
