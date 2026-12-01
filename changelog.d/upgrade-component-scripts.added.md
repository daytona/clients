**Migration tool: Vue, Svelte and Astro components** — `npx @daytona/upgrade`
now migrates the script blocks of `.vue`, `.svelte` and `.astro` files (Vue
`<script>` and `<script setup>`, Svelte module and instance scripts, the Astro
frontmatter and template scripts, `lang="ts"` included) like `.ts` and `.js`
sources, and leaves markup and styles byte-for-byte unchanged. A Daytona import
outside a migrated block still gets an `unsupported-file` item, and a client
call in markup (`{daytona.list()}`) gets a `fixme` item naming its `.v0` form.
