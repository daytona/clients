**Migration tool: Vue, Svelte and Astro components** — `npx @daytona/upgrade`
now migrates the script blocks of `.vue`, `.svelte` and `.astro` files (Vue
`<script>` and `<script setup>`, Svelte module and instance scripts, the Astro
frontmatter and template scripts, `lang="ts"` included) like `.ts` and `.js`
sources, and leaves markup and styles byte-for-byte unchanged. A Daytona import
outside a migrated block still gets an `unsupported-file` item. Markup is not
rewritten, so a Daytona component whose markup may call a client method that
moved to `.v0` (`{daytona.list()}`) is left unchanged and reported, with a
`fixme` item at each such call.
