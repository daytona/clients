**Python: reading a part header folded over many lines** — the bulk file read
joins a header's continuation lines once instead of copying the value for every
line, so a response with a header folded over hundreds of thousands of lines is
read in linear time, as in the TypeScript and Go SDKs.
