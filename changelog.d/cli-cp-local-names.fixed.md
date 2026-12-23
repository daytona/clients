**CLI `sandbox cp` local names** — a download into a local directory, with
or without `-r`, names the copy after the sandbox file or directory only when
that name is one plain local file name: `.` and `..` are refused everywhere,
and on Windows so are names holding `\`, `:` or `* ? " < > |`, names made
only of dots and spaces, and reserved device names such as `CON` or
`NUL.txt`. The copy is refused before anything is written; name the local
destination instead.
