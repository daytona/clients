**CLI directory copies on Windows refuse drive-qualified link targets** —
`daytona sandbox cp -r` now refuses, on Windows, a symbolic or hard link whose
target carries a volume name (`C:..`, `D:file`, `C:dir\file`, also after a
leading `.\` or `\`) or any other colon, as it already refuses absolute and
parent-relative targets. The same rule applies when the CLI archives a local
directory (`sandbox cp -r` uploads and `daytona image build` contexts).
