/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { execFileSync } from 'node:child_process';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { componentEdits, componentScripts, componentSources } from '../src/components.js';
import { COMPONENT_ESCAPE } from '../src/run.js';
import { contents, installFakeSdk, invoke, temporaryProject } from './helpers.js';
import { suggestionMapping } from './suggestion-mapping.js';

const manifest = '{"type":"module","dependencies":{"@daytonaio/sdk":"0.224.0"}}';
const imp = "import { Daytona } from '@daytonaio/sdk'";
const img = "import { Image } from '@daytonaio/sdk'";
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
      '<p>x</p>\n<script lang="ts">\n  import { Daytona } from "@daytonaio/sdk";\n  const daytona = new Daytona();\n  const list = daytona.list;\n</script>\n' });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(report(result.output).items).toContainEqual({ file: 'Comp.svelte', line: 5, column: 16, kind: 'fixme',
      message: 'Review extracted client method `daytona.list` manually: moving it to .v0 changes its this receiver.' });
    expect(readFileSync(join(root, 'Comp.svelte'), 'utf8')).toContain(
      '  // FIXME(daytona-upgrade): Review extracted client method `daytona.list` manually: moving it to .v0 changes its this receiver.\n  const list = daytona.list;\n');
    expect(JSON.stringify(report(result.output))).not.toContain('daytona-upgrade.ts');
  });

  it('keeps a FIXME for a statement that starts on the script tag line inside the block', async () => {
    // Given
    const root = temporaryProject({ 'package.json': manifest,
      'App.vue': '<template><p>x</p></template>\n<script setup>new Daytona().list.call(null)\nimport { Daytona } from "@daytonaio/sdk"\n</script>\n' });
    // When
    const result = await invoke(root);
    // Then
    expect(result.code).toBe(0);
    const after = readFileSync(join(root, 'App.vue'), 'utf8');
    expect(after.startsWith('<template><p>x</p></template>\n<script setup>')).toBe(true);
    expect(after).toMatch(/^<script setup>\/\/ FIXME\(daytona-upgrade\): .*\nnew Daytona\(\)\.list\.call\(null\)\nimport \{ Daytona \} from "@daytona\/sdk"\n<\/script>\n$/m);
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

  // Every component the earlier markup-following design missed: each hands a
  // Daytona import or client to code outside its scripts and is left unchanged.
  const escapes: Readonly<Record<string, readonly [string, string, string]>> = {
    // Instance properties, setup() and computed returns, props, chains, loops.
    'Opt.vue': [`<script>\n${imp}\nexport default {\n  data() { return { daytona: new Daytona() } },\n  methods: { make() { return this.daytona.create() } },\n}\n</script>\n<template><button @click="daytona.list()">List</button></template>\n`, 'Daytona', 'is stored in an object'],
    'Setup.vue': [`<script>\n${imp}\nexport default {\n  setup() { const client = new Daytona(); return { client } },\n}\n</script>\n<template><button @click="client.list()">List</button></template>\n`, 'client', 'is stored in an object'],
    'Computed.vue': [`<script>\n${imp}\nexport default { computed: { sdk() { return new Daytona() } } }\n</script>\n<template><p>{{ sdk.get('x') }}</p></template>\n`, 'Daytona', 'is returned'],
    'SetupSpread.vue': [`<script>\n${imp}\nconst extra = () => ({ api: new Daytona() })\nexport default { setup() { return { ...extra() } } }\n</script>\n<template><p>{{ api.list() }}</p></template>\n`, 'Daytona', 'is stored in an object'],
    'Nested.vue': [`<script>\nimport { reactive } from 'vue'\n${imp}\nexport default { setup() { const state = reactive({ daytona: new Daytona() }); return { state } } }\n</script>\n<template><p>{{ state.daytona.list() }}</p></template>\n`, 'Daytona', 'is stored in an object'],
    'VFor.vue': [`<script>\n${imp}\nexport default { data() { return { clients: [new Daytona()] } } }\n</script>\n<template><p v-for="c in clients">{{ c.list() }}</p></template>\n`, 'Daytona', 'is stored in an array'],
    'SetupSugar.vue': [`<script setup>\n${imp}\nconst daytona = new Daytona()\n</script>\n<template><p>{{ daytona.list() }}</p></template>\n`, 'daytona', 'is referenced outside the script blocks'],
    'SetupDestr.vue': [`<script setup lang="ts">\nimport type { Daytona } from '@daytonaio/sdk'\nconst { client } = defineProps<{ client: Daytona }>()\n</script>\n<template><p>{{ client.list() }}</p></template>\n`, 'client', 'is referenced outside the script blocks'],
    'Props.vue': [`<script setup lang="ts">\nimport type { Daytona } from '@daytonaio/sdk'\nconst props = defineProps<{ client: Daytona }>()\n</script>\n<template><p>{{ props.client.create() }}</p></template>\n`, 'props', 'is referenced outside the script blocks'],
    'Svelte.svelte': [`<script>\n  ${imp};\n  let { client } = $props();\n</script>\n<p>{client.list()}</p>\n`, 'Daytona', 'is imported but not used in the script'],
    'SvelteDefault.svelte': [`<script>\n  ${imp};\n  let { client = new Daytona() } = $props();\n</script>\n<p>{client.list()}</p>\n`, 'client', 'is referenced outside the script blocks'],
    'SvelteTyped.svelte': [`<script lang="ts">\n  import type { Daytona } from '@daytonaio/sdk';\n  let { client }: { client: Daytona } = $props();\n</script>\n<p>{client.list()}</p>\n`, 'client', 'is referenced outside the script blocks'],
    'Svelte4.svelte': [`<script lang="ts">\n  import type { Daytona } from '@daytonaio/sdk';\n  export let client: Daytona;\n</script>\n<p>x</p>\n`, 'client', 'is exported'],
    'AstroProps.astro': [`---\nimport type { Daytona } from '@daytonaio/sdk'\nconst { client } = Astro.props as { client: Daytona }\n---\n<p>{client.list()}</p>\n`, 'client', 'is referenced outside the script blocks'],
    'AstroNew.astro': [`---\n${imp}\nconst { daytona } = { daytona: new Daytona() }\n---\n<p>{(await daytona.list()).length}</p>\n`, 'Daytona', 'is stored in an object'],
    // Hand-offs to other components and code: props, spread, shorthand, slots, provide, setContext.
    'Parent.vue': [`<script setup>\n${imp}\nconst daytona = new Daytona()\nawait daytona.list()\n</script>\n<template><Child :client="daytona" /></template>\n`, 'daytona', 'is referenced outside the script blocks'],
    'SlotOwner.vue': [`<script setup>\n${imp}\nconst client = new Daytona()\nawait client.list()\n</script>\n<template><slot :api="client" /></template>\n`, 'client', 'is referenced outside the script blocks'],
    'Provider.vue': [`<script setup>\nimport { provide } from 'vue'\n${imp}\nconst daytona = new Daytona()\nprovide('d', daytona)\n</script>\n<template><slot /></template>\n`, 'daytona', 'is passed as an argument'],
    'SvParent.svelte': [`<script>\n  ${imp};\n  const daytona = new Daytona();\n  const props = { client: daytona };\n</script>\n<Child {...props} />\n`, 'daytona', 'is stored in an object'],
    'SvShorthand.svelte': [`<script>\n  ${imp};\n  const daytona = new Daytona();\n  daytona.list();\n</script>\n<Child {daytona} />\n`, 'daytona', 'is referenced outside the script blocks'],
    'CtxOwner.svelte': [`<script>\n  import { setContext } from 'svelte';\n  ${imp};\n  const c = new Daytona();\n  setContext('c', c);\n</script>\n<slot />\n`, 'c', 'is passed as an argument'],
    'Store.svelte': [`<script>\n  import { writable } from 'svelte/store';\n  ${imp};\n  const client = writable(new Daytona());\n</script>\n<p>x</p>\n`, 'Daytona', 'is passed as an argument'],
    'AstroParent.astro': [`---\n${imp}\nconst daytona = new Daytona()\n---\n<Child client={daytona} />\n`, 'daytona', 'is referenced outside the script blocks'],
    // Markup forms a lexical access scan missed: non-null, comments, optional brackets, style-like tags.
    'NonNull.vue': [`<script setup lang="ts">\n${imp}\nconst daytona: Daytona | undefined = new Daytona()\n</script>\n<template><p>{{ daytona!.list() }}</p></template>\n`, 'daytona', 'is referenced outside the script blocks'],
    'Comment.vue': [`<script setup>\n${imp}\nconst daytona = new Daytona()\n</script>\n<template><p>{{ daytona/* c */.list() }}</p></template>\n`, 'daytona', 'is referenced outside the script blocks'],
    'OptBracket.vue': [`<script setup>\n${imp}\nconst daytona = new Daytona()\n</script>\n<template><p>{{ daytona?.['list']() }}</p></template>\n`, 'daytona', 'is referenced outside the script blocks'],
    'StyleComp.vue': [`<script setup>\n${imp}\nconst daytona = new Daytona()\n</script>\n<template><style-picker /><p>{{ daytona.list() }}</p></template>\n<style scoped>p { color: red }</style>\n`, 'daytona', 'is referenced outside the script blocks'],
    'Snippet.svelte': [`<script>\n  ${imp};\n  const daytona = new Daytona();\n</script>\n{#snippet row(c)}<p>{c.list()}</p>{/snippet}\n{@render row(daytona)}\n`, 'daytona', 'is referenced outside the script blocks'],
    // Aliases, exports, subclasses and unclassified uses.
    'Alias.vue': [`<script setup>\n${imp}\nconst daytona = new Daytona()\nconst d = daytona\nawait d.list()\n</script>\n<template><p>x</p></template>\n`, 'daytona', 'is aliased'],
    'Exported.vue': [`<script lang="ts">\n${imp}\nexport const daytona = new Daytona()\n</script>\n<template><p>x</p></template>\n`, 'daytona', 'is exported'],
    'Subclass.svelte': [`<script>\n  ${imp};\n  class Mine extends Daytona {}\n  new Mine().list();\n</script>\n<p>x</p>\n`, 'Daytona', 'is extended'],
    'Reassigned.vue': [`<script setup>\n${imp}\nlet daytona = new Daytona()\ndaytona = makeOther()\n</script>\n<template><p>x</p></template>\n`, 'daytona', 'is reassigned'],
    'Cast.vue': [`<script setup lang="ts">\n${imp}\nuse(other as Daytona)\n</script>\n<template><p>x</p></template>\n`, 'Daytona', 'is used in a type the tool cannot follow'],
    'Dynamic.vue': [`<script setup>\n${imp}\nconst d = new Daytona()\nawait d[name]()\n</script>\n<template><p>x</p></template>\n`, 'd', 'is read through a member the tool cannot follow'],
    // A client read through a member of a framework object is not rewritten
    // while the client behind it may be: it stays a Daytona binding.
    'NuxtMarkup.vue': [`<script setup>\n${img}\nconst image = Image.base('python:3.12')\nconst daytona = useNuxtApp().$daytona\n</script>\n<template><button @click="daytona.create({ image })">x</button></template>\n`, 'daytona', 'is referenced outside the script blocks'],
    'Nuxt.vue': [`<script setup>\n${img}\nconst image = Image.base('python:3.12')\nconst daytona = useNuxtApp().$daytona\nconst all = await daytona.list()\n</script>\n<template><button @click="daytona.delete(all[0])">x</button></template>\n`, 'daytona', 'is referenced outside the script blocks'],
    'LocalsMarkup.astro': [`---\n${img}\nconst image = Image.base('python:3.12')\nconst daytona = Astro.locals.daytona\n---\n<p>{(await daytona.list()).length}</p>\n`, 'daytona', 'is referenced outside the script blocks'],
    'Locals.astro': [`---\n${img}\nconst image = Image.base('python:3.12')\nconst daytona = Astro.locals.daytona\nconst sb = await daytona.create({ image })\n---\n<p>{(await daytona.list()).length}</p>\n`, 'image', 'is stored in an object'],
    // Markup the tool cannot read.
    // Values read through members of a Daytona value are Daytona values too:
    // results, and clients read from a container named like one.
    'Result.vue': [`<script setup>\n${imp}\nconst d = new Daytona()\nconst sandbox = await d.create()\n</script>\n<template><button @click="sandbox.start()">{{ sandbox.id }}</button></template>\n`, 'sandbox', 'is referenced outside the script blocks'],
    'ResultRef.vue': [`<script setup>\n${imp}\nimport { ref } from 'vue'\nconst d = new Daytona()\nconst items = ref([])\nitems.value = await d.list()\n</script>\n<template><p>x</p></template>\n`, 'd', 'is assigned'],
    'Pinia.vue': [`<script setup lang="ts">\n${img}\nimport { useDaytonaStore } from './stores'\nconst image = Image.base('python:3.12')\nconst daytonaStore = useDaytonaStore()\nconst daytona = daytonaStore.client\n</script>\n<template><button @click="daytona.create({ image })">New</button></template>\n`, 'daytona', 'is referenced outside the script blocks'],
    'AstroChain.astro': [`---\n${img}\nconst image = Image.base('python:3.12')\nconst daytonaLocals = Astro.locals\nconst daytona = daytonaLocals.daytona\n---\n<p>{(await daytona.list()).length}</p>\n`, 'daytona', 'is referenced outside the script blocks'],
    'NsAlias.vue': [`<script setup>\nimport * as sdk from '@daytonaio/sdk'\nconst D = sdk.Daytona\nawait new D().list()\n</script>\n<template><button @click="new D().delete(x)">x</button></template>\n`, 'D', 'is referenced outside the script blocks'],
    'Callback.vue': [`<script setup>\n${imp}\nimport { ref } from 'vue'\nconst d = new Daytona()\nconst last = ref()\n;(await d.list()).forEach(s => { last.value = s })\n</script>\n<template><p>x</p></template>\n`, 's', 'is assigned'],
    // A client handed to a container, or a value to a method of a binding that
    // is only plausibly a client: never trusted.
    'SetClient.vue': [`<script setup>\n${imp}\nconst daytonaStore = useDaytonaStore()\ndaytonaStore.setClient(new Daytona())\n</script>\n<template><p>x</p></template>\n`, 'Daytona', 'is passed as an argument'],
    'SetClientVar.vue': [`<script setup>\n${imp}\nconst daytona = new Daytona()\nconst daytonaStore = useDaytonaStore()\ndaytonaStore.setClient(daytona)\n</script>\n<template><p>x</p></template>\n`, 'daytona', 'is passed as an argument'],
    'Patch.vue': [`<script setup>\n${imp}\nconst daytonaStore = useDaytonaStore()\ndaytonaStore.$patch({ client: new Daytona() })\n</script>\n<template><p>x</p></template>\n`, 'Daytona', 'is stored in an object'],
    'NuxtProvide.vue': [`<script setup>\n${imp}\nconst daytonaApp = useNuxtApp()\ndaytonaApp.provide('sdk', new Daytona())\n</script>\n<template><p>x</p></template>\n`, 'Daytona', 'is passed as an argument'],
    'PropsMap.vue': [`<script setup lang="ts">\n${imp}\nconst props = defineProps<{ registry: Map<string, Daytona> }>()\nprops.registry.set('main', new Daytona())\n</script>\n<template><p>x</p></template>\n`, 'Daytona', 'is passed as an argument'],
    'ClientToClient.vue': [`<script setup>\n${imp}\nconst d = new Daytona()\nd.create(new Daytona())\n</script>\n<template><p>x</p></template>\n`, 'Daytona', 'is passed as an argument'],
    'Tagged.vue': [`<script setup>\n${imp}\nconst daytona = new Daytona()\nconst pick = (_s, v) => v\nconst c = pick\`\${daytona}\`\nawait daytona.list()\n</script>\n<template><p>x</p></template>\n`, 'daytona', 'is used as a value'],
    // A client that comes in from outside: its provider may stay on 0.x, so
    // the component is left unchanged even when it only uses it in the script.
    'InjectConsumer.vue': [`<script setup lang="ts">\nimport { inject } from 'vue'\nimport type { Daytona } from '@daytonaio/sdk'\nconst daytona = inject<Daytona>('daytona')!\nawait daytona.create()\n</script>\n<template><p>x</p></template>\n`, 'daytona', 'comes from outside the component'],
    'InjectAnnotated.vue': [`<script setup lang="ts">\nimport { inject } from 'vue'\nimport type { Daytona } from '@daytonaio/sdk'\nconst client: Daytona = inject('daytona')!\nawait client.create()\n</script>\n<template><p>x</p></template>\n`, 'client', 'comes from outside the component'],
    'PropsConsumer.vue': [`<script setup lang="ts">\nimport type { Daytona } from '@daytonaio/sdk'\nconst props = defineProps<{ client: Daytona }>()\nawait props.client.list()\n</script>\n<template><p>x</p></template>\n`, 'props', 'comes from outside the component'],
    'PropsConsumer.svelte': [`<script lang="ts">\n  import type { Daytona } from '@daytonaio/sdk';\n  let { client }: { client: Daytona } = $props();\n  client.create();\n</script>\n<p>x</p>\n`, 'client', 'comes from outside the component'],
    'CtxConsumer.svelte': [`<script lang="ts">\n  import { getContext } from 'svelte';\n  import type { Daytona } from '@daytonaio/sdk';\n  const client = getContext<Daytona>('daytona');\n  client.create();\n</script>\n<p>x</p>\n`, 'client', 'comes from outside the component'],
    'PropsConsumer.astro': [`---\nimport type { Daytona } from '@daytonaio/sdk'\nconst { client } = Astro.props as { client: Daytona }\nconst sandbox = await client.create()\n---\n<p>x</p>\n`, 'client', 'comes from outside the component'],
    'StatusProps.astro': [`---\nimport type { Daytona } from '@daytonaio/sdk'\ninterface Props { client: Daytona }\nconst { client } = Astro.props\nconst count = (await client.list()).length\n---\n<p>{count}</p>\n`, 'Props', 'comes from outside the component'],
    'NuxtScript.vue': [`<script setup>\n${img}\nconst image = Image.base('python:3.12')\nconst daytona = useNuxtApp().$daytona\nconst ok = (await daytona.list()).length > 0\n</script>\n<template><p>{{ ok }}</p></template>\n`, 'daytona', 'comes from outside the component'],
    'Global.vue': [`<script setup>\n${img}\nImage.base('x')\nawait daytona.list()\n</script>\n<template><p>x</p></template>\n`, 'daytona', 'comes from outside the component'],
    'TypedParam.vue': [`<script setup lang="ts">\n${imp}\nasync function stop(client: Daytona) { await client.stop(await client.get('x')) }\n</script>\n<template><button @click="stop">x</button></template>\n`, 'client', 'comes from outside the component'],
    'SelfClose.vue': [`<template src="./ext.html" />\n<script setup>\n${imp}\nconst daytona = new Daytona()\nawait daytona.list()\n</script>\n`, '<template src="./ext.html">', 'loads the markup from a file the tool does not read'],
    'UpperSrc.vue': [`<TEMPLATE SRC=./ext.html></TEMPLATE>\n<script setup>\n${imp}\nconst daytona = new Daytona()\nawait daytona.list()\n</script>\n`, '<template src="./ext.html">', 'loads the markup from a file the tool does not read'],
    'NestedSrc.svelte': [`<script>\n  ${imp};\n  const daytona = new Daytona();\n  daytona.list();\n</script>\n<template src='./ext.html' />\n`, '<template src>', 'loads the markup from a file the tool does not read'],
    'Ext.vue': [`<template src="./ext.html"></template>\n<script setup>\n${imp}\nconst daytona = new Daytona()\nconst all = await daytona.list()\n</script>\n`, '<template src="./ext.html">', 'loads the markup from a file the tool does not read'],
    'Uni.svelte': [`<script>\n  ${imp};\n  const daytona = new Daytona();\n  daytona.list();\n</script>\n<p>{d\\u0061ytona.get('x')}</p>\n`, '\\\\u0', 'is an escape sequence outside the script blocks that may spell a Daytona binding'],
    'DollarName.vue': [`<script setup>\n${imp}\nconst $daytona = new Daytona()\nawait $daytona.list()\n</script>\n<template><p>{{ $daytona.get('x') }}</p></template>\n`, '\\$daytona', 'is referenced outside the script blocks'],
    'UniBrace.vue': [`<script setup>\n${imp}\nconst daytona = new Daytona()\nawait daytona.list()\n</script>\n<template><p>{{ d\\u{61}ytona.get('x') }}</p></template>\n`, '\\\\u{', 'is an escape sequence outside the script blocks that may spell a Daytona binding'],
    'EntityDec.vue': [`<script setup>\n${imp}\nconst daytona = new Daytona()\nawait daytona.list()\n</script>\n<template><p :x="d&#97;ytona.get('x')">x</p></template>\n`, '&#', 'is a character reference outside the script blocks that may spell a Daytona binding'],
    'EntityHex.svelte': [`<script>\n  ${imp};\n  const daytona = new Daytona();\n  daytona.list();\n</script>\n<p>{d&#x61;ytona.get('x')}</p>\n`, '&#', 'is a character reference outside the script blocks that may spell a Daytona binding'],
    'EntityNamed.astro': [`---\n${imp}\nconst $daytona = new Daytona()\nawait $daytona.list()\n---\n<p>{&dollar;daytona.get('x')}</p>\n`, '&dollar;', 'is a character reference outside the script blocks that may spell a Daytona binding'],
    'Text.vue': [`<script setup>\n${imp}\nconst d = new Daytona()\nawait d.list()\n</script>\n<template><h1>Daytona sandboxes</h1></template>\n`, 'Daytona', 'is referenced outside the script blocks'],
  };
  it.each(Object.entries(escapes))('leaves %s unchanged with a file item naming the escaping use', async (file, [text, name, reason]) => {
    // Given
    const root = temporaryProject({ 'package.json': manifest, [file]: text, 'ext.html': '<button @click="daytona.delete(all[0])">x</button>\n' });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, file), 'utf8')).toBe(text);
    const items = report(result.output).items.filter(item => item.file === file && item.kind === 'unsupported-file' && item.line === 0);
    expect(items).toHaveLength(1);
    expect(items[0]?.message).toMatch(new RegExp(`^\`${name}\` ${reason} \\(line \\d+, column \\d+\\); `));
    expect(items[0]?.message.endsWith(COMPONENT_ESCAPE)).toBe(true);
  });

  it('migrates values passed to methods of a proven client or a Daytona import', async () => {
    // Given
    const vue = `<script setup lang="ts">\n${imp}\n${img}\nconst daytona = new Daytona()\nconst image = Image.base('python:3.12')\n` +
      "const sandbox = await daytona.create({ image })\nawait daytona.delete(sandbox)\n</script>\n<template><p>x</p></template>\n";
    const root = temporaryProject({ 'package.json': manifest, 'App.vue': vue });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(report(result.output).items.filter(item => item.kind === 'unsupported-file')).toEqual([]);
    expect(contents(root)['App.vue']).toContain('await daytona.v0.create({ image })\nawait daytona.v0.delete(sandbox)');
  });

  it('places edits after astral characters in markup at the right offsets', async () => {
    // Given: emoji (two UTF-16 units each) before and between the script blocks.
    const vue = `<template><p>\u{1F680}\u{1F600} sandboxes</p></template>\n<script setup>\n${imp}\nconst d = new Daytona()\n` +
      "if ((await d.list()).length > 0) console.log('\u{1F680}')\n</script>\n<style>p::before { content: '\u{1F600}' }</style>\n";
    const root = temporaryProject({ 'package.json': manifest, 'App.vue': vue });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, 'App.vue'), 'utf8')).toBe(vue.replace("'@daytonaio/sdk'", "'@daytona/sdk'").replace('await d.list()', 'await d.v0.list()'));
  });

  it('migrates a component whose markup uses character references only between words', async () => {
    // Given
    const vue = `<script setup>\n${imp}\nconst d = new Daytona()\nif ((await d.list()).length > 0) console.log('ok')\n</script>\n<template><p>Tom &amp; Jerry &nbsp; &copy; 2026</p></template>\n`;
    const root = temporaryProject({ 'package.json': manifest, 'App.vue': vue });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(report(result.output).items.filter(item => item.kind === 'unsupported-file')).toEqual([]);
    expect(readFileSync(join(root, 'App.vue'), 'utf8')).toContain('await d.v0.list()');
  });

  it('names the position of the escaping use', async () => {
    // Given
    const root = temporaryProject({ 'package.json': manifest,
      'Parent.vue': `<script setup>\n${imp}\nconst daytona = new Daytona()\n</script>\n<template><Child :client="daytona" /></template>\n` });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(report(result.output).items).toContainEqual({ file: 'Parent.vue', line: 0, column: 0, kind: 'unsupported-file',
      message: `\`daytona\` is referenced outside the script blocks (line 5, column 27); ${COMPONENT_ESCAPE}` });
  });

  // A project module the run does not rewrite keeps its 0.x client, so a
  // component that imports a client from one is left unchanged.
  it.each([
    ['a skipped directory', 'build/client.ts', './build/client'],
    ['another skipped directory', 'out/client.ts', './out/client'],
    ['a Git-ignored file', 'gen/client.ts', './gen/client'],
    ['a file outside the scanned folder', '../shared/client.ts', '../shared/client'],
  ])('leaves a component unchanged when its client comes from %s', async (_label, provider, specifier) => {
    // Given
    const outer = temporaryProject({ [`shared/client.ts`]: "import { Daytona } from '@daytonaio/sdk';\nexport const daytona = new Daytona();\n" });
    const root = join(outer, 'app');
    const vue = `<script setup>\nimport { daytona } from '${specifier}'\nconst ok = (await daytona.list()).length > 0\n</script>\n<template><p>{{ ok }}</p></template>\n`;
    const files: Record<string, string> = { 'package.json': manifest, 'Run.vue': vue, '.gitignore': 'gen/\n',
      'tsconfig.json': '{"compilerOptions":{"allowJs":true,"module":"esnext","moduleResolution":"bundler"},"include":["**/*.ts","../shared/**/*.ts"]}' };
    if (!provider.startsWith('../')) files[provider] = "import { Daytona } from '@daytonaio/sdk';\nexport const daytona = new Daytona();\n";
    for (const [file, text] of Object.entries(files)) {
      mkdirSync(join(root, file, '..'), { recursive: true });
      writeFileSync(join(root, file), text);
    }
    execFileSync('git', ['init', '--quiet', root]);
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, 'Run.vue'), 'utf8')).toBe(vue);
    expect(report(result.output).items).toContainEqual(expect.objectContaining({ file: 'Run.vue', line: 0, kind: 'unsupported-file',
      message: expect.stringMatching(/^`daytona` comes from outside the component/) }));
  });

  // A project module the run rewrites can still hand on a client it did not
  // make: a re-export, a forwarding constant, a global or a registry read.
  const client = "import { Daytona } from '@daytonaio/sdk';\nexport const daytona = new Daytona();\n";
  it.each([
    ['a re-export from a skipped directory', "export { daytona } from '../out/client';\n"],
    ['an export * from a skipped directory', "export * from '../build/client';\n"],
    ['a forwarding constant', "import { daytona as d } from '../out/client';\nexport const daytona = d;\n"],
    ['a default export of a namespace member', "import * as c from '../out/client';\nexport default c.daytona;\n"],
    ['a typed constant read from a global', "import type { Daytona } from '@daytonaio/sdk';\nexport const daytona = (globalThis as any).__daytona as Daytona;\n"],
    ['a registry read', "import type { Daytona } from '@daytonaio/sdk';\nconst registry = new Map<string, Daytona>();\nexport const daytona: Daytona = registry.get('x')!;\n"],
  ])('leaves a component unchanged when a migrated module hands on its client through %s', async (label, lib) => {
    // Given
    const specifier = label.startsWith('a default') ? "import daytona from './lib/index'" : "import { daytona } from './lib/index'";
    const vue = `<script setup lang="ts">\n${specifier}\nconst ok = (await daytona.list()).length > 0\n</script>\n<template><p>{{ ok }}</p></template>\n`;
    const root = temporaryProject({ 'package.json': manifest, 'Run.vue': vue, 'lib/index.ts': lib, 'out/client.ts': client, 'build/client.ts': client,
      'tsconfig.json': '{"compilerOptions":{"allowJs":true,"strict":true,"module":"esnext","moduleResolution":"bundler"},"include":["**/*.ts"]}' });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, 'Run.vue'), 'utf8')).toBe(vue);
    expect(report(result.output).items).toContainEqual(expect.objectContaining({ file: 'Run.vue', line: 0, kind: 'unsupported-file',
      message: expect.stringMatching(/^`daytona` comes from outside the component/) }));
  });

  // A binding made inside but written later holds whatever was written last.
  const legacy = "import { Daytona } from '@daytonaio/sdk';\nexport const legacy = new Daytona();\nexport const legacyHolder = { client: new Daytona() };\n";
  it.each([
    ['a factory that reassigns its local from a skipped directory',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nfunction createClient() { let client = new Daytona(); if (legacy) client = legacy; return client }\nexport const daytona = createClient();\n"],
    ['a factory that reassigns its local from a global',
      "import { Daytona } from '@daytonaio/sdk';\nfunction createClient() { let client = new Daytona(); if ((globalThis as any).__daytona) client = (globalThis as any).__daytona; return client }\nexport const daytona = createClient();\n"],
    ['a reassigned module binding behind a function',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nlet client = new Daytona();\nclient = legacy;\nfunction current() { return client }\nexport const daytona = current();\n"],
    ['a getter over a binding a setter replaces',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nlet client = new Daytona();\nexport function useLegacyClient() { client = legacy }\nexport function getClient() { return client }\nexport const daytona = getClient();\n"],
    ['a factory local written through a cast from a global',
      "import { Daytona } from '@daytonaio/sdk';\nfunction createClient() { let client = new Daytona(); const shared = (globalThis as any).__daytona; if (shared) (client as any) = shared; return client }\nexport const daytona = createClient();\n"],
    ['a binding written through an angle-bracket cast in a setter',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nlet client = new Daytona();\nexport function useLegacy() { (<any>client) = legacy }\nfunction current() { return client }\nexport const daytona = current();\n"],
    ['a binding written through satisfies in a setter',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nlet client = new Daytona();\nexport function useLegacy() { (client satisfies Daytona) = legacy }\nfunction current() { return client }\nexport const daytona = current();\n"],
    ['a factory local written through a destructuring default',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nfunction createClient() { let client = new Daytona(); [client = new Daytona()] = [legacy]; return client }\nexport const daytona = createClient();\n"],
    ['a static adopt method of a client subclass',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { static adopt(existing: Daytona): Daytona { return existing } }\nexport const daytona = Client.adopt(legacy);\n"],
    ['a static property of a client subclass',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { static fallback = legacy }\nexport const daytona = Client.fallback;\n"],
    ['a method of a client subclass',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { pick() { return legacy } }\nexport const daytona = new Client().pick();\n"],
    ['a getter of a client subclass',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { get fallback() { return legacy } }\nexport const daytona = new Client().fallback;\n"],
    ['a factory local written as a loop variable',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nfunction createClient() { let client = new Daytona(); for (client of [legacy]) {} return client }\nexport const daytona = createClient();\n"],
    ['a client subclass whose constructor returns another object',
      "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { constructor() { super(); return legacy as Client } }\nexport const daytona = new Client();\n"],
    // Only a const made with `new Daytona()` / `Daytona.create()` in a
    // migrated module is provable; every other shape is refused.
    ['a factory function', "import { Daytona } from '@daytonaio/sdk';\nexport function make() { return new Daytona(); }\nexport const daytona = make();\n"],
    ['a static factory of a client subclass', "import { Daytona } from '@daytonaio/sdk';\nclass Client extends Daytona { static make(): Client { return new Client() } }\nexport const daytona = Client.make();\n"],
    ['a static property of a client subclass that makes its own client', "import { Daytona } from '@daytonaio/sdk';\nclass Client extends Daytona { static shared = new Client() }\nexport const daytona = Client.shared;\n"],
    ['a construction of a client subclass', "import { Daytona } from '@daytonaio/sdk';\nclass Client extends Daytona {}\nexport const daytona = new Client();\n"],
    ['a factory local written only with new clients', "import { Daytona } from '@daytonaio/sdk';\nfunction createClient(fresh: boolean) { let client = new Daytona(); if (fresh) client = new Daytona(); return client }\nexport const daytona = createClient(true);\n"],
    ['a module let made with new Daytona()', "import { Daytona } from '@daytonaio/sdk';\nexport let daytona = new Daytona();\n"],
    ['a holder read through a parameter typed as a project class', "import { Daytona } from '@daytonaio/sdk';\nimport { legacyHolder } from '../out/legacy';\nclass Holder { client: Daytona = new Daytona() }\nfunction clientOf(h: Holder) { return h.client }\nexport const daytona = clientOf(legacyHolder);\n"],
    ['a structurally assigned holder', "import { Daytona } from '@daytonaio/sdk';\nimport { legacyHolder } from '../out/legacy';\nclass Holder { client: Daytona = new Daytona() }\nconst h: Holder = legacyHolder;\nexport const daytona = h.client;\n"],
    ['a subclass override behind a base-class type', "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Base { client: Daytona = new Daytona() }\nclass Legacy extends Base { override client = legacy }\nconst b: Base = new Legacy();\nexport const daytona = b.client;\n"],
    ['a private field set in the constructor', "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { #c: Daytona = new Daytona(); constructor(c?: Daytona) { super(); if (c) this.#c = c } get c() { return this.#c } }\nexport const daytona = new Client(legacy).c;\n"],
    ['a reassigned prototype method', "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { pick(): Daytona { return new Daytona() } }\nClient.prototype.pick = () => legacy;\nexport const daytona = new Client().pick();\n"],
    ['a reassigned static method', "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { static make(): Daytona { return new Daytona() } }\nClient.make = () => legacy;\nexport const daytona = Client.make();\n"],
    ['an element-access write to a static property', "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { static fallback: Daytona = new Daytona() }\nClient['fallback'] = legacy;\nexport const daytona = Client.fallback;\n"],
    ['a quoted static property name', "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { static 'fb': Daytona = new Daytona() }\nClient.fb = legacy;\nexport const daytona = Client.fb;\n"],
    ['a reflective write to a static property', "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy';\nclass Client extends Daytona { static fallback: Daytona = new Daytona() }\nObject.assign(Client, { fallback: legacy });\nexport const daytona = Client.fallback;\n"],
    ['a binding written through a compound assignment',
      "import { Daytona } from '@daytonaio/sdk';\nlet client: any = new Daytona();\nclient ??= (globalThis as any).__daytona;\nfunction current() { return client }\nexport const daytona = current();\n"],
  ])('leaves a component unchanged when its client comes from %s', async (_label, lib) => {
    // Given
    const vue = "<script setup lang=\"ts\">\nimport { daytona } from './lib/index'\nconst ok = (await daytona.list()).length > 0\n</script>\n<template><p>{{ ok }}</p></template>\n";
    const root = temporaryProject({ 'package.json': manifest, 'Run.vue': vue, 'lib/index.ts': lib, 'out/legacy.ts': legacy,
      'tsconfig.json': '{"compilerOptions":{"allowJs":true,"strict":true,"module":"esnext","moduleResolution":"bundler"},"include":["**/*.ts"]}' });
    // With SDK types, so that the analysis proves the imported client.
    installFakeSdk(root);
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, 'Run.vue'), 'utf8')).toBe(vue);
    expect(report(result.output).items).toContainEqual(expect.objectContaining({ file: 'Run.vue', line: 0, kind: 'unsupported-file',
      message: expect.stringMatching(/^`daytona` comes from outside the component/) }));
  });

  it('leaves a component unchanged when its client comes from a reassigned function in a JavaScript module', async () => {
    // Given
    const vue = "<script setup>\nimport { daytona } from './lib/index.js'\nconst ok = (await daytona.list()).length > 0\n</script>\n<template><p>{{ ok }}</p></template>\n";
    const lib = "import { Daytona } from '@daytonaio/sdk';\nimport { legacy } from '../out/legacy.js';\nfunction make() { return new Daytona() }\nmake = () => legacy;\nexport const daytona = make();\n";
    const root = temporaryProject({ 'package.json': manifest, 'Run.vue': vue, 'lib/index.js': lib, 'out/legacy.js': legacy });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(readFileSync(join(root, 'Run.vue'), 'utf8')).toBe(vue);
    expect(report(result.output).items).toContainEqual(expect.objectContaining({ file: 'Run.vue', line: 0, kind: 'unsupported-file',
      message: expect.stringMatching(/^`daytona` comes from outside the component/) }));
  });

  it.each([
    ['a const made with new Daytona()', { 'lib/index.ts': "import { Daytona } from '@daytonaio/sdk';\nexport const daytona = new Daytona();\n" }],
    ['a const made with Daytona.create()', { 'lib/index.ts': "import { Daytona } from '@daytonaio/sdk';\nexport const daytona = (Daytona as any).create() as Daytona;\n" }],
    ['a const re-exported through a barrel', { 'lib/client.ts': "import { Daytona } from '@daytonaio/sdk';\nexport const daytona = new Daytona();\n", 'lib/index.ts': "export { daytona } from './client';\n" }],
    ['a const exported under another name', { 'lib/index.ts': "import { Daytona } from '@daytonaio/sdk';\nconst d = new Daytona();\nexport { d as daytona };\n" }],
    ['a const made from a namespace import', { 'lib/index.ts': "import * as sdk from '@daytonaio/sdk';\nexport const daytona = new sdk.Daytona();\n" }],
  ])('migrates a component that imports %s the run migrates', async (_label, files) => {
    // Given
    const vue = "<script setup lang=\"ts\">\nimport { daytona } from './lib/index'\nconst ok = (await daytona.list()).length > 0\n</script>\n<template><p>{{ ok }}</p></template>\n";
    const root = temporaryProject({ 'package.json': manifest, 'Run.vue': vue, ...files });
    installFakeSdk(root);
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(report(result.output).items.filter(item => item.kind === 'unsupported-file')).toEqual([]);
    expect(readFileSync(join(root, 'Run.vue'), 'utf8')).toContain('daytona.v0.list()');
  });

  it('migrates a component whose client comes from a project module the run migrates', async () => {
    // Given
    const vue = "<script setup>\nimport { daytona } from './lib/client'\nconst ok = (await daytona.list()).length > 0\n</script>\n<template><p>x</p></template>\n";
    const root = temporaryProject({ 'package.json': manifest, 'Run.vue': vue,
      'lib/client.ts': "import { Daytona } from '@daytonaio/sdk';\nexport const daytona = new Daytona();\n" });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(report(result.output).items.filter(item => item.kind === 'unsupported-file')).toEqual([]);
    expect(contents(root)['lib/client.ts']).toContain("from '@daytona/sdk'");
  });

  it('leaves a component that uses a client from a project module in its markup unchanged', async () => {
    // Given
    const lib = "import { Daytona } from '@daytonaio/sdk';\nexport const daytona = new Daytona();\n";
    const svelte = "<script>\n  import { daytona } from './lib';\n  daytona.create();\n</script>\n<p>{daytona.list()}</p>\n";
    const astro = "---\nimport { daytona } from './lib'\nawait daytona.create()\nconst d = daytona\n---\n<p>{d.list()}</p>\n";
    const root = temporaryProject({ 'package.json': manifest, 'lib.ts': lib, 'LibOnly.svelte': svelte, 'Alias.astro': astro });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(contents(root)['LibOnly.svelte']).toBe(svelte);
    expect(contents(root)['Alias.astro']).toBe(astro);
    expect(report(result.output).items).toEqual(expect.arrayContaining([
      expect.objectContaining({ file: 'LibOnly.svelte', line: 0, kind: 'unsupported-file', message: expect.stringMatching(/^`daytona` is referenced outside the script blocks/) }),
      expect.objectContaining({ file: 'Alias.astro', line: 0, kind: 'unsupported-file', message: expect.stringMatching(/^`daytona` is aliased/) }),
    ]));
  });

  it('migrates components whose Daytona imports, clients and results stay inside their scripts', async () => {
    // Given: a client and its results used only in calls on Daytona values,
    // as arguments to them, in callbacks of them and where only a primitive
    // comes out; markup that shows no Daytona value.
    const vue = `<script setup lang="ts">\n${imp}\nimport { DaytonaError } from '@daytonaio/sdk'\nimport { ref } from 'vue'\nconst d = new Daytona()\n` +
      "const count = ref(0)\nconst image = Image.base('python:3.12')\nasync function run() {\n  const sandbox = await d.create({ image })\n" +
      '  const items = await d.list()\n  items.forEach(item => { item.refreshData() })\n  if (items.length > 1) count.value++\n  count.value = `${sandbox.id}`.length\n' +
      '  try { await d.delete(sandbox) } catch (error) { if (!(error instanceof DaytonaError)) throw error }\n' +
      "  await d.create({ image: Image.base('python:3.12') })\n  await d.create({ image: Image.debianSlim('3.12').pipInstall(['numpy']) })\n" +
      '  await d.get(sandbox.id)\n  for (const s of await d.list()) await d.delete(s)\n  const all = await d.list()\n  for (const t of all) await d.delete(t)\n}\n</script>\n' +
      '<template><button @click="run">{{ count }}</button></template>\n<style>.list { color: red }</style>\n';
    const svelte = `<script context="module">\n  ${imp};\n  const daytona = new Daytona();\n</script>\n<script>\n  let total = 0;\n  async function load() { if ((await daytona.list()).length > 0) total += 1; }\n</script>\n<button on:click={load}>{total}</button>\n`;
    const plain = '<script>\nexport default { data() { return { items: new Map() } } }\n</script>\n<template><p>{{ items.get(1) }}</p></template>\n';
    const imageImport = "import { Image } from '@daytonaio/sdk'\n";
    const root = temporaryProject({ 'package.json': manifest, 'App.vue': vue.replace(`${imp}\n`, `${imp}\n${imageImport}`), 'Count.svelte': svelte, 'Plain.vue': plain });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(report(result.output).items.filter(item => item.kind === 'unsupported-file')).toEqual([]);
    const app = contents(root)['App.vue'] ?? '';
    for (const call of ['d.v0.create({ image })', 'd.v0.list()', 'd.v0.delete(sandbox)', "d.v0.create({ image: Image.base('python:3.12') })",
      "d.v0.create({ image: Image.debianSlim('3.12').pipInstall(['numpy']) })", 'd.v0.get(sandbox.id)', 'd.v0.delete(s)', 'd.v0.delete(t)']) expect(app).toContain(call);
    expect(app.slice(app.indexOf('</script>'))).toBe(vue.slice(vue.indexOf('</script>')));
    expect(contents(root)['Count.svelte']).toBe(svelte.replace("'@daytonaio/sdk'", "'@daytona/sdk'").replace('daytona.list()', 'daytona.v0.list()'));
    expect(contents(root)['Plain.vue']).toBe(plain);
  });

  it('does not check a component it has nothing to change in', async () => {
    // Given: already on SDK 2.x, with a client in markup.
    const text = "<script setup>\nimport { Daytona } from '@daytona/sdk'\nconst daytona = new Daytona()\n</script>\n<template><Child :client=\"daytona\" /></template>\n";
    const root = temporaryProject({ 'package.json': '{"dependencies":{"@daytona/sdk":"^2.0.0"}}', 'App.vue': text });
    // When
    const result = await invoke(root, ['--json']);
    // Then
    expect(result.code).toBe(0);
    expect(contents(root)['App.vue']).toBe(text);
    expect(report(result.output).items.filter(item => item.kind === 'unsupported-file')).toEqual([]);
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
