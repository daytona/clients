**Migration tool: Vue, Svelte and Astro components** — `npx @daytona/upgrade`
now migrates the script blocks of `.vue`, `.svelte` and `.astro` files (Vue
`<script>` and `<script setup>`, Svelte module and instance scripts, the Astro
frontmatter and template scripts, `lang="ts"` included) like `.ts` and `.js`
sources, and leaves markup and styles byte-for-byte unchanged. A Daytona import
outside a migrated block still gets an `unsupported-file` item. Markup is not
rewritten, so a component is migrated only when its Daytona imports, clients
and the values read from them provably stay inside its script blocks; one that
uses them in markup (a sandbox list, `sandbox.id`), hands them on (props,
`provide`, `setContext`, stores, exports, …), receives them from outside (props,
`inject`, `getContext`, framework objects) or loads its markup from another
file is left unchanged and reported.
