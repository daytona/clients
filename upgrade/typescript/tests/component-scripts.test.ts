/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { componentEdits, componentScripts, componentSources } from '../src/components.js';
import { MARKUP_BLOCKED } from '../src/component-markup.js';
import { contents, invoke, temporaryProject } from './helpers.js';
import { suggestionMapping } from './suggestion-mapping.js';

const manifest = '{"type":"module","dependencies":{"@daytonaio/sdk":"0.224.0"}}';
const imp = "import { Daytona } from '@daytonaio/sdk'";
const report = (output: string): { readonly items: readonly { readonly file: string; readonly line: number; readonly column: number; readonly kind: string; readonly message: string }[]; readonly changedFiles: readonly string[] } => JSON.parse(output);

function scripts(file: string, text: string): readonly { readonly extension: string; readonly blocks: readonly string[] }[] | undefined {
  return componentScripts(file, text)?.map(group => ({ extension: group.extension, blocks: group.blocks.map(block => text.slice(block.start, block.end)) }));
}

/** The component text outside its script blocks, in order. */
function markup(file: string, text: string): readonly string[] {
  const blocks = (componentScripts(file, text) ?? []).flatMap(group => group.blocks).sort((a, b) => a.start - b.start);
  const parts: string[] = [];
  let cursor = 0;
  for (const block of blocks) { parts.push(text.slice(cursor, block.start)); cursor = block.end; }
  parts.push(text.slice(cursor));
  return parts;
}

describe('component script blocks', () => {
  it('finds every top-level Vue script block and its language', () => {
    // Given
    const text = '<template><p>{{ a < b ? "<script>" : "" }}</p><template v-if="x"><i/></template></template>\n' +
      '<script lang="tsx">export default {}</script>\n<script setup lang="ts">const a = 1</script>\n' +
      '<docs><script>not code</script></docs>\n<script src="./external.ts"></script>\n';
    // When
    const result = scripts('App.vue', text);
    // Then
    expect(result).toEqual([{ extension: '.tsx', blocks: ['export default {}', 'const a = 1'] }]);
  });

  it('skips Svelte scripts nested in markup and other script types', () => {
    // Given
    const text = '<script context="module">export const prerender = true;</script>\n' +
      '<svelte:head><script src="https://example.test/x.js"></script><script>window.x = 1</script></svelte:head>\n' +
      '<script lang="ts">let x: number = 1;</script>\n{#if x < 1}<p title={"}"}>{x}</p>{/if}\n' +
      '<script type="application/ld+json">{"a": 1}</script>\n';
    // When
    const result = scripts('Comp.svelte', text);
    // Then
    expect(result).toEqual([{ extension: '.ts', blocks: ['export const prerender = true;', 'let x: number = 1;'] }]);
  });

  it('leaves Svelte scripts inside {#if}, {#each}, {#await}, {#key} and {#snippet} blocks out', () => {
    // Given
    const text = '{#if x}<script>inner()</script>{/if}<script>top()</script>\n' +
      '{#each xs as x (x)}<script>a()</script>{/each}{#await p then v}<script>b()</script>{/await}\n' +
      '{#key k}<script>c()</script>{/key}{#snippet s()}<script>d()</script>{/snippet}<script context="module">mod()</script>\n';
    // When / Then
    expect(scripts('Comp.svelte', text)).toEqual([{ extension: '.js', blocks: ['top()', 'mod()'] }]);
  });

  it('reads expressions inside quoted Svelte attribute values', () => {
    // Given
    const text = '<p class="a {x ? "b" : "c"}">x</p>\n<script>top()</script>\n';
    // When / Then
    expect(scripts('Comp.svelte', text)).toEqual([{ extension: '.js', blocks: ['top()'] }]);
  });

  it('reads quoted Astro attribute values as literal text', () => {
    // Given
    const text = '---\nconst a = 1;\n---\n<p title="use { to open">x</p><p title=\'a { b\'>y</p>\n<script>console.log(1)</script>\n';
    // When / Then
    expect(scripts('Page.astro', text)).toEqual([
      { extension: '.ts', blocks: ['const a = 1;\n'] },
      { extension: '.ts', blocks: ['console.log(1)'] },
    ]);
  });

  it('reads the Astro frontmatter and each template script on its own', () => {
    // Given
    const text = '---\r\nconst a = 1;\r\n---\r\n<div>{[1].map(n => <span>{n}</span>)}</div>\r\n' +
      '<script>console.log(1)</script>\r\n<script is:inline>console.log(2)</script>\r\n';
    // When
    const result = scripts('Page.astro', text);
    // Then
    expect(result).toEqual([
      { extension: '.ts', blocks: ['const a = 1;\r\n'] },
      { extension: '.ts', blocks: ['console.log(1)'] },
      { extension: '.js', blocks: ['console.log(2)'] },
    ]);
  });

  it('places edits in script blocks and refuses edits that would touch markup', () => {
    // Given
    const text = '<p>x</p>\n<script>a()</script>\n<script setup>b()</script>\n';
    const [source] = componentSources('App.vue', text) ?? [];
    if (!source) throw new Error('no script source');
    const first = text.indexOf('a()');
    const second = text.indexOf('b()');
    // When / Then: an insertion on a tag line moves into the block on that line.
    expect(componentEdits(source, [{ start: first - 8, end: first - 8, text: '/* c */' }])).toEqual([{ start: first, end: first, text: '/* c */' }]);
    expect(componentEdits(source, [{ start: 0, end: 3, text: 'x' }])).toBeUndefined();
    expect(componentEdits(source, [{ start: first, end: second + 3, text: '' }])).toBeUndefined();
    expect(componentEdits(source, [{ start: 0, end: 3, text: '' }])).toEqual([]);
  });

  it('reads markup and regular expressions inside Astro and Svelte expressions', () => {
    // Given
    const astro = '---\nconst items = [1];\n---\n<ul>{items.map(item => <li title={`${item}`}>It\'s {item}<br></li>)}</ul>\n' +
      '<p>{/[}{]/.test("x") ? <b>Don\'t</b> : a < b}</p>\n<script>console.log(1)</script>\n';
    const svelte = '<script>let a = 1, b = 2;</script>\n<p>{a < b ? "}" : `${a}`}{/}/.source}</p>\n<script context="module">export const x = 1;</script>\n';
    // When / Then
    expect(scripts('Page.astro', astro)).toEqual([
      { extension: '.ts', blocks: ['const items = [1];\n'] },
      { extension: '.ts', blocks: ['console.log(1)'] },
    ]);
    expect(scripts('Comp.svelte', svelte)).toEqual([{ extension: '.js', blocks: ['let a = 1, b = 2;', 'export const x = 1;'] }]);
  });

  it.each([
    ['App.vue', '<template><p>x</p></template>\n<script>import "@daytonaio/sdk"\n'],
    ['Comp.svelte', '<script>import "@daytonaio/sdk"</script>\n<!-- unterminated'],
    ['Page.astro', '---\nimport "@daytonaio/sdk";\n<p>x</p>\n'],
  ])('cannot read the structure of a malformed %s', (file, text) => {
    // When / Then
    expect(componentScripts(file, text)).toBeUndefined();
  });

  it('migrates script blocks and leaves every other byte of the component unchanged', async () => {
    // Given
    const vue = '<template>\n  <p :title="a > b">{{ a < b }}</p>\n</template>\n\n<script setup lang="ts">\n' +
      "import { Daytona } from '@daytonaio/sdk'\nconst daytona = new Daytona()\nawait daytona.create()\n</script>\n\n<style>\np { color: red }\n</style>\n";
    const root = temporaryProject({ 'package.json': manifest, 'App.vue': vue });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    const after = readFileSync(join(root, 'App.vue'), 'utf8');
    expect(after).toContain("import { Daytona } from '@daytona/sdk'\nconst daytona = new Daytona()\nawait daytona.v0.create()\n");
    expect(markup('App.vue', after)).toEqual(markup('App.vue', vue));
    expect(report(result.output).changedFiles).toEqual(['App.vue', 'package.json']);
  });

  it('reports items at the component file, line and column', async () => {
    // Given
    const root = temporaryProject({ 'package.json': manifest, 'Comp.svelte':
      '<p>x</p>\n<script lang="ts">\n  import { Daytona } from "@daytonaio/sdk";\n  const daytona = makeClient();\n  daytona.create();\n</script>\n' });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(report(result.output).items).toContainEqual({ file: 'Comp.svelte', line: 5, column: 3, kind: 'fixme',
      message: 'if `daytona` is a Daytona client, use `daytona.v0.create(...)` (SDK 2.x moved client methods to .v0)' });
    expect(readFileSync(join(root, 'Comp.svelte'), 'utf8')).toContain(
      '  // FIXME(daytona-upgrade): if `daytona` is a Daytona client, use `daytona.v0.create(...)` (SDK 2.x moved client methods to .v0)\n  daytona.create();\n');
    expect(JSON.stringify(report(result.output))).not.toContain('daytona-upgrade.ts');
  });

  it('keeps a FIXME for a statement that starts on the script tag line inside the block', async () => {
    // Given
    const root = temporaryProject({ 'package.json': manifest,
      'App.vue': '<template><p>x</p></template>\n<script setup>daytona.create()\n</script>\n' });
    // When
    const result = await invoke(root);
    // Then
    expect(result.code).toBe(0);
    const after = readFileSync(join(root, 'App.vue'), 'utf8');
    expect(after.startsWith('<template><p>x</p></template>\n<script setup>')).toBe(true);
    expect(after).toMatch(/^<script setup>\/\/ FIXME\(daytona-upgrade\): .*\ndaytona\.create\(\)\n<\/script>\n$/m);
  });

  it('analyzes the script blocks of one Vue component together', async () => {
    // Given: the setup block reassigns the client the other block created.
    const root = temporaryProject({ 'package.json': manifest, 'App.vue': '<script lang="ts">\n' +
      "import { Daytona } from '@daytonaio/sdk'\nexport let daytona = new Daytona()\n</script>\n" +
      '<script setup lang="ts">\ndaytona = makeOther()\nawait daytona.create()\n</script>\n' });
    // When
    const result = await invoke(root);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, 'App.vue'), 'utf8')).not.toContain('daytona.v0.create()');
  });

  it('reports Daytona imports outside migrated script blocks', async () => {
    // Given
    const root = temporaryProject({ 'package.json': manifest,
      'App.vue': '<template><p>import "@daytonaio/sdk"</p></template>\n<script lang="coffee">\nimport "@daytonaio/sdk"\n</script>\n' +
        '<script setup>\nconst ready = true\n</script>\n',
      'Coffee.vue': '<script lang="coffee">\nimport "@daytonaio/sdk"\n</script>\n',
      'Broken.svelte': '<script>\nimport { Daytona } from "@daytonaio/sdk";\n</script>\n<!-- unterminated\n',
      'Unparsable.vue': '<script setup>\nimport { Daytona } from "@daytonaio/sdk"\nconst = 1\n</script>\n' });
    const before = contents(root);
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    const items = report(result.output).items.filter(item => item.kind === 'unsupported-file');
    expect(items).toEqual(expect.arrayContaining([
      { file: 'App.vue', line: 1, column: 1, kind: 'unsupported-file', message: 'Daytona import outside a migrated script block; migrate it manually.' },
      { file: 'App.vue', line: 3, column: 1, kind: 'unsupported-file', message: 'Daytona import outside a migrated script block; migrate it manually.' },
      { file: 'Broken.svelte', line: 2, column: 1, kind: 'unsupported-file', message: 'Daytona import in an unsupported file; migrate its script manually.' },
      { file: 'Coffee.vue', line: 2, column: 1, kind: 'unsupported-file', message: 'Daytona import in an unsupported file; migrate its script manually.' },
      { file: 'Unparsable.vue', line: 2, column: 1, kind: 'unsupported-file', message: 'Daytona import in an unsupported file; migrate its script manually.' },
    ]));
    expect(items).toHaveLength(5);
    for (const file of ['App.vue', 'Broken.svelte', 'Coffee.vue', 'Unparsable.vue']) expect(contents(root)[file]).toBe(before[file]);
  });

  it('refuses a custom API URL in a component script', async () => {
    // Given
    const root = temporaryProject({ 'package.json': manifest, 'Page.astro':
      "---\nimport { Daytona } from '@daytonaio/sdk';\nconst daytona = new Daytona({ apiUrl: 'https://daytona.example.test/api' });\n---\n<p>x</p>\n" });
    const before = contents(root);
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(2);
    expect(JSON.parse(result.output)).toMatchObject({ refused: { reason: 'custom-api-url' } });
    expect(report(result.output).items).toContainEqual(expect.objectContaining({ file: 'Page.astro', line: 3, kind: 'custom-api-url' }));
    expect(contents(root)).toEqual(before);
  });

  it('removes suggestion comments from script blocks only', async () => {
    // Given
    const vue = '<template>\n  <pre>// daytona-v2: shown text</pre>\n</template>\n<script setup>\n// daytona-v2: d.v2.list()\nawait d.v0.list()\n</script>\n';
    const root = temporaryProject({ 'package.json': '{"dependencies":{"@daytona/sdk":"^2.0.0"}}', 'App.vue': vue });
    // When
    const result = await invoke(root, ['--remove-suggestions']);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, 'App.vue'), 'utf8')).toBe(vue.replace('// daytona-v2: d.v2.list()\n', ''));
  });

  it('adds suggestions to the Astro frontmatter and a template script of one component', async () => {
    // Given
    const astro = "---\nimport { Daytona } from '@daytona/sdk';\nconst d = new Daytona();\nawait d.v0.list();\n---\n" +
      "<p>x</p>\n<script>\nimport { Daytona } from '@daytona/sdk';\nawait new Daytona().v0.list();\n</script>\n";
    const root = temporaryProject({ 'package.json': '{"dependencies":{"@daytona/sdk":"^2.0.0"}}', 'Page.astro': astro });
    // When
    const result = await invoke(root, ['--suggest-v2'], suggestionMapping);
    // Then
    expect(result.code).toBe(0);
    const after = readFileSync(join(root, 'Page.astro'), 'utf8');
    expect(after.match(/\/\/ daytona-v2: .*\.v2\.list\(\)/g)).toHaveLength(2);
    expect(markup('Page.astro', after)).toEqual(markup('Page.astro', astro));
  });

  it('leaves a component unchanged when its markup may call a moved client member, with a file item and per-call items', async () => {
    // Given
    const root = temporaryProject({ 'package.json': manifest,
      'Page.astro': "---\nimport { Daytona } from '@daytonaio/sdk';\nconst daytona = new Daytona();\n---\n<p>{(await daytona.list()).length} sandboxes</p>\n",
      'App.vue': "<script setup>\nimport { Daytona } from '@daytonaio/sdk'\nconst daytona = new Daytona()\n</script>\n<template><button @click=\"daytona.create()\">New</button></template>\n",
      'C.svelte': "<script>\n  import { Daytona } from '@daytonaio/sdk';\n  const daytona = new Daytona();\n</script>\n{#await daytona.list() then items}<p>{items.length}</p>{/await}\n",
      'Named.vue': "<script setup>\nimport { getDaytona } from './client'\nconst daytonaClient = getDaytona()\nconst list = [1]\n</script>\n<template><p>{{ daytonaClient.list() }} {{ list.length }}</p></template>\n",
      'Props.vue': "<script setup lang=\"ts\">\nimport type { Daytona } from '@daytonaio/sdk'\nconst props = defineProps<{ client: Daytona }>()\n</script>\n<template><p>{{ props.client.create() }} {{ load().list() }} {{ client['get']('x') }}</p></template>\n",
      'client.ts': 'export function getDaytona(): unknown { return undefined; }\n' });
    const before = contents(root);
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    const items = report(result.output).items.filter(item => item.kind === 'fixme' || item.kind === 'unsupported-file');
    const plausible = (name: string, member: string): string =>
      `if \`${name}\` is a Daytona client, use \`${name}.v0.${member}(...)\` in this component markup, which is not migrated (SDK 2.x moved client methods to .v0)`;
    expect(items).toEqual(expect.arrayContaining([
      ...['Page.astro', 'App.vue', 'C.svelte', 'Named.vue', 'Props.vue'].map(file => ({ file, line: 0, column: 0, kind: 'unsupported-file', message: MARKUP_BLOCKED })),
      { file: 'Page.astro', line: 5, column: 12, kind: 'fixme',
        message: '`daytona.list(...)` in component markup is not migrated; use `daytona.v0.list(...)` (SDK 2.x moved client methods to .v0)' },
      { file: 'App.vue', line: 5, column: 27, kind: 'fixme',
        message: '`daytona.create(...)` in component markup is not migrated; use `daytona.v0.create(...)` (SDK 2.x moved client methods to .v0)' },
      { file: 'C.svelte', line: 5, column: 9, kind: 'fixme',
        message: '`daytona.list(...)` in component markup is not migrated; use `daytona.v0.list(...)` (SDK 2.x moved client methods to .v0)' },
      { file: 'Named.vue', line: 6, column: 17, kind: 'fixme', message: plausible('daytonaClient', 'list') },
      { file: 'Props.vue', line: 5, column: 17, kind: 'fixme', message: plausible('props.client', 'create') },
      { file: 'Props.vue', line: 5, column: 65, kind: 'fixme', message: plausible('client', 'get') },
    ]));
    // `load().list()` has no plain receiver: the file item covers it.
    expect(items.filter(item => item.file === 'Props.vue')).toHaveLength(3);
    for (const file of ['Page.astro', 'App.vue', 'C.svelte', 'Named.vue', 'Props.vue']) expect(contents(root)[file]).toBe(before[file]);
    expect(report(result.output).changedFiles).toEqual(['package.json']);
  });

  // Every form earlier reviews found the markup scan missing: component
  // instance properties, setup()/data()/computed returns, destructured props,
  // member chains and loop variables. Each file is left unchanged.
  it.each(Object.entries({
    'Opt.vue': `<script>\n${imp}\nexport default {\n  data() { return { daytona: new Daytona() } },\n  methods: { make() { return this.daytona.create() } },\n}\n</script>\n<template><button @click="daytona.list()">List</button></template>\n`,
    'Setup.vue': `<script>\n${imp}\nexport default {\n  setup() { const client = new Daytona(); return { client } },\n}\n</script>\n<template><button @click="client.list()">List</button></template>\n`,
    'Computed.vue': `<script>\n${imp}\nexport default { computed: { sdk() { return new Daytona() } } }\n</script>\n<template><p>{{ sdk.get('x') }}</p></template>\n`,
    'SetupSpread.vue': `<script>\n${imp}\nconst extra = () => ({ api: new Daytona() })\nexport default { setup() { return { ...extra() } } }\n</script>\n<template><p>{{ api.list() }}</p></template>\n`,
    'TopColl.vue': `<script>\n${imp}\nconst client = 'not a client'\nexport default { setup() { return { client: new Daytona() } } }\n</script>\n<template><p>{{ client.list() }}</p></template>\n`,
    'Nested.vue': `<script>\nimport { reactive } from 'vue'\n${imp}\nexport default { setup() { const state = reactive({ daytona: new Daytona() }); return { state } } }\n</script>\n<template><p>{{ state.daytona.list() }} {{ $data.d2.list() }}</p></template>\n`,
    'SetupDestr.vue': `<script setup lang="ts">\nimport type { Daytona } from '@daytonaio/sdk'\nconst { client } = defineProps<{ client: Daytona }>()\n</script>\n<template><p>{{ client.list() }}</p></template>\n`,
    'SetupDestr2.vue': `<script setup>\n${imp}\nconst { daytona } = { daytona: new Daytona() }\n</script>\n<template><p>{{ daytona.list() }}</p></template>\n`,
    'VFor.vue': `<script>\n${imp}\nexport default { data() { return { clients: [new Daytona()] } } }\n</script>\n<template><p v-for="c in clients">{{ c.list() }}</p></template>\n`,
    'Svelte.svelte': `<script>\n  ${imp};\n  let { client } = $props();\n</script>\n<p>{client.list()}</p>\n`,
    'SvelteDefault.svelte': `<script>\n  ${imp};\n  let { client = new Daytona() } = $props();\n</script>\n<p>{client.list()}</p>\n`,
    'SvelteTyped.svelte': `<script lang="ts">\n  import type { Daytona } from '@daytonaio/sdk';\n  let { client }: { client: Daytona } = $props();\n</script>\n<p>{client.list()}</p>\n`,
    'AstroProps.astro': `---\nimport type { Daytona } from '@daytonaio/sdk'\nconst { client } = Astro.props as { client: Daytona }\n---\n<p>{client.list()}</p>\n`,
    'AstroNew.astro': `---\n${imp}\nconst { daytona } = { daytona: new Daytona() }\n---\n<p>{(await daytona.list()).length}</p>\n`,
    'AstroChain.astro': `<script>\n${imp}\nnew Daytona()\n</script>\n<p>{Astro.props.client.list()}</p>\n`,
  }))('leaves %s unchanged and reports it', async (file, text) => {
    // Given
    const root = temporaryProject({ 'package.json': manifest, [file]: text });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, file), 'utf8')).toBe(text);
    expect(report(result.output).items).toContainEqual({ file, line: 0, column: 0, kind: 'unsupported-file', message: MARKUP_BLOCKED });
    // A per-call item at the markup line of the access.
    const markupLine = text.split('\n').findIndex(line => /\.(?:list|get)\(/.test(line) && !line.includes('this.')) + 1;
    expect(report(result.output).items).toContainEqual(expect.objectContaining({ file, line: markupLine, kind: 'fixme' }));
  });

  it('migrates components whose markup reaches no moved client member, or mentions no SDK and no client binding', async () => {
    // Given
    const vue = "<script setup>\nimport { Daytona } from '@daytonaio/sdk'\nconst daytona = new Daytona()\nconst sandboxes = await daytona.list()\n</script>\n" +
      '<template><p :title="daytona.v0.list">{{ sandboxes.length }}</p></template>\n<style>.list { color: red } a.get { x: 1 }</style>\n';
    const plain = '<script>\nexport default { data() { return { items: new Map() } } }\n</script>\n<template><p>{{ items.get(1) }}</p></template>\n';
    const root = temporaryProject({ 'package.json': manifest, 'App.vue': vue, 'Plain.vue': plain });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, 'App.vue'), 'utf8')).toBe(vue.replace("'@daytonaio/sdk'", "'@daytona/sdk'").replace('await daytona.list()', 'await daytona.v0.list()'));
    expect(readFileSync(join(root, 'Plain.vue'), 'utf8')).toBe(plain);
    expect(report(result.output).items.filter(item => item.kind === 'fixme' || item.kind === 'unsupported-file')).toEqual([]);
  });

  it('fails the run before writing when an edit cannot be placed in the script blocks', async () => {
    // Given: one import statement spans two Vue blocks.
    const root = temporaryProject({ 'package.json': manifest, 'ok.ts': "import { Daytona } from '@daytonaio/sdk';\nnew Daytona().create();\n",
      'X.vue': '<script>\nimport { Daytona,</script>\n<script setup>\n Image } from "@daytonaio/sdk"\nconst d = new Daytona(); d.create(); Image.base("x")\n</script>\n' });
    const before = contents(root);
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(1);
    expect(report(result.output).changedFiles).toEqual([]);
    expect(report(result.output).items).toContainEqual({ file: 'X.vue', line: 0, column: 0, kind: 'unsupported-file',
      message: "Cannot apply the planned edits inside this component's script blocks; no files were written. Migrate its script manually, then rerun." });
    expect(contents(root)).toEqual(before);
  });

  it('treats component extensions case-insensitively', async () => {
    // Given
    const root = temporaryProject({ 'package.json': manifest,
      'App.VUE': '<template><p>import "@daytonaio/sdk"</p></template>\n<script setup>\nimport { Daytona } from "@daytonaio/sdk"\nnew Daytona().create()\n</script>\n' });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, 'App.VUE'), 'utf8')).toContain('new Daytona().v0.create()');
    expect(report(result.output).items).toContainEqual({ file: 'App.VUE', line: 1, column: 1, kind: 'unsupported-file',
      message: 'Daytona import outside a migrated script block; migrate it manually.' });
  });
});
