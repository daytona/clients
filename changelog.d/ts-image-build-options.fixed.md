**TypeScript image builds keep the options they were called with** —
`images.build()` with local files and `images.buildFromContext()` with a
directory read the caller's options object again after archiving the files, so
changing or reusing that object while a build was starting could give it
another build's name, region, CPU architecture, idle expiry or timeouts. Both
now copy their options when called. `images.pull()` does too: changing `wait`
during a pull no longer changes whether that pull waits.
