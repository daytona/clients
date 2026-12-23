**Python: reading long part headers** — the bulk file read joins a header's
continuation lines once and walks a Content-Disposition header's parameters by
position instead of copying the rest of the header for each one, so a header
folded over many lines or carrying many parameters is read in linear time, as
in the TypeScript and Go SDKs.
