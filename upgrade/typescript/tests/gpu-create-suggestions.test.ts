/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { expect, it } from 'vitest';
import type { Report } from '../src/model.js';
import { loadMapping } from '../src/mapping.js';
import { invoke, temporaryProject } from './helpers.js';

const HEADER = `import { Daytona, GpuType } from '@daytonaio/sdk';
import * as sdk from '@daytonaio/sdk';
declare const count: number;
declare const kind: GpuType;
declare const rest: { gpu: number };
declare const resources: { gpu: number };
const client = new Daytona();
`;
const UNNAMED = (name: string, value: string): string =>
  `v2 GpuType does not name ${name}: the suggestion passes the type name ${value}, which createGpu sends unchanged; the API answers 400 naming the valid types if it does not offer it`;
const COMPARISON = (literal: string, lower: string): string =>
  `v2 GPU type names are lowercase ('h100'; GpuType is a type in v2, not a value): this comparison with ${literal} does not match a v2 GPU type; compare with ${lower}`;

function project(source: string, dependency = '"@daytonaio/sdk":"^0.231.1"'): string {
  return temporaryProject({
    'package.json': `{"type":"module","dependencies":{${dependency}}}`,
    'tsconfig.json': '{"compilerOptions":{"strict":true,"module":"NodeNext","moduleResolution":"NodeNext"}}',
    'app.ts': source,
  });
}

async function report(source: string, dependency?: string, mode = '--suggest-v2'): Promise<{ readonly report: Report; readonly root: string }> {
  const root = project(source, dependency);
  const result = await invoke(root, [mode, '--json']);
  expect(result.code, result.errors).toBe(0);
  return { report: JSON.parse(result.output), root };
}

async function creates(source: string): Promise<readonly { readonly v2: string | null; readonly notes: readonly string[] }[]> {
  const { report: found } = await report(HEADER + source);
  return found.items.flatMap(item => item.suggestion?.id === 'client.create' ? [item.suggestion] : []);
}

it('suggests createGpu with the count and the type when a create asks for GPUs (as the Python tool)', async () => {
  // Given 0.x creates whose resources ask for GPUs: a v2-named type, an array
  // mixing an unnamed member, an uppercase string and a v2 string, and an unnamed member.
  const found = await creates(`await client.create({ image: 'img', resources: { cpu: 4, gpu: 2, gpuType: GpuType.H100 } });
await client.create({ image: 'img', resources: { gpuType: [sdk.GpuType.B200, 'RTX-4090', 'h100'] } });
await client.create({ image: 'img', resources: { gpu: 8, gpuType: GpuType.MI355X } }, { timeout: 0 });
`);
  // When / Then each gets the GPU create, and an unnamed type is passed as its lowercase name with a note.
  expect(found.map(({ v2 }) => v2)).toEqual([
    "client.v2.createGpu(image, { region, gpuType: 'h100', gpuCount: 2 })",
    "client.v2.createGpu(image, { region, gpuType: ['b200', 'rtx-4090', 'h100'] })",
    "client.v2.createGpu(image, { region, gpuType: 'mi355x', gpuCount: 8 })",
  ]);
  const entry = loadMapping().suggestions.find(({ id }) => id === 'client.create');
  expect(found[0]?.notes).toEqual(entry?.gpu?.notes.ts);
  expect(found[1]?.notes.slice(-2)).toEqual([UNNAMED('B200', "'b200'"), UNNAMED('RTX_4090', "'rtx-4090'")]);
  expect(found[2]?.notes.at(-1)).toBe(UNNAMED('MI355X', "'mi355x'"));
});

it('escapes a type name that needs escaping in a string literal', async () => {
  // Given a GPU create whose type string holds a quote, a backslash and a newline.
  const found = await creates("await client.create({ image: 'img', resources: { gpuType: 'A\\'B\\\\C\\nD\"E' } });\n");
  // Then the suggested type is a valid literal of the name, kept as written (no version names it).
  expect(found.map(({ v2 }) => v2)).toEqual(["client.v2.createGpu(image, { region, gpuType: 'A\\'B\\\\C\\nD\"E' })"]);
});

it('passes a type it cannot read as written, with a note', async () => {
  // Given GPU creates whose count and type are variables, the type once in shorthand.
  const found = await creates("await client.create({ image: 'img', resources: { gpu: count, gpuType: kind } });\n" +
    "const gpuType = kind;\nawait client.create({ image: 'img', resources: { gpu: count, gpuType } });\n");
  // Then both are passed as written, and the notes ask for lowercase names and say a count of 0 keeps create().
  expect(found.map(({ v2 }) => v2)).toEqual(['client.v2.createGpu(image, { region, gpuType: kind, gpuCount: count })',
    'client.v2.createGpu(image, { region, gpuType, gpuCount: count })']);
  expect(found[1]?.notes).toEqual(found[0]?.notes);
  expect(found[0]?.notes.slice(-2)).toEqual([
    "gpuType is passed as written, but v2 GPU type names are lowercase ('h100', not 'H100'): lower-case a 0.x GpuType or an uppercase type name (gpuType.toLowerCase(), or each item of an array)",
    'gpuCount is passed as written: if it can be 0, that create asked for no GPUs in 0.x, so keep create() for that case (the API refuses a gpuCount below 1)',
  ]);
});

it('proves the GPU create after the default pass moved it to the v0 module', async () => {
  // Given upgraded source: the root client and the v0 GpuType.
  const { report: found } = await report(`import { Daytona } from '@daytona/sdk';
import { GpuType } from '@daytona/sdk/v0';
const client = new Daytona();
await client.v0.create({ image: 'img', resources: { gpuType: GpuType.H200 } });
`, '"@daytona/sdk":"^2.0.0"');
  // Then the GPU create is suggested.
  expect(found.items.flatMap(item => item.kind === 'suggestion' && item.suggestion ? [item.suggestion.v2] : []))
    .toEqual(["client.v2.createGpu(image, { region, gpuType: 'h200' })"]);
});

it.each([
  ['a count of 0', "await client.create({ image: 'img', resources: { cpu: 2, gpu: 0, gpuType: GpuType.H100 } });"],
  ['no count and no type', "await client.create({ image: 'img', resources: { cpu: 2, gpu: undefined } });"],
  ['no type', "await client.create({ image: 'img', resources: { gpuType: undefined } });"],
  ['a spread that may replace a field', "await client.create({ image: 'img', resources: { gpu: 1, ...rest } });"],
  ['a spread on the parameters', "await client.create({ image: 'img', resources: { gpu: 1 }, ...rest });"],
  ['resources bound to a name', "await client.create({ image: 'img', resources });"],
  ['a computed resources key', "await client.create({ image: 'img', ['resources']: { gpu: 1 } });"],
])('keeps the ordinary form for %s', async (_name, call) => {
  // Given a create whose resources do not provably ask for GPUs.
  const found = await creates(`${call}\n`);
  // Then its row keeps the ordinary form.
  expect(found.map(({ v2 }) => v2)).toEqual(['client.v2.create(image, { region })']);
});

it('suggests the lowercase name for a comparison with an uppercase GPU type name (as the Python tool)', async () => {
  // Given comparisons with 0.x type names, of gpuType field reads and of other operands.
  const { report: found, root } = await report(`${HEADER}declare const gpuName: string;
const sandbox = await client.create();
if (sandbox.gpuType === 'H100' || 'RTX-4090' !== (sandbox.gpuType as string) || sdk.GpuType.RTX_4090) console.log(gpuName);
const same = sandbox.gpuType == 'H100';
const other = gpuName === 'H100' || sandbox.gpuType === 'h100' || String(sandbox.gpuType) < 'H100' || 'B200' === sdk.GpuType.B200;
console.log(same, other);
`);
  // When / Then the two comparisons of a type field with an uppercase name get one comment line each on their
  // statement, the 0.x member reads get their own, and nothing else is flagged.
  const messages = found.items.filter(item => item.kind === 'suggestion' && item.suggestion === undefined).map(item => item.message);
  expect(messages).toEqual([COMPARISON("'H100'", "'h100'"), COMPARISON("'RTX-4090'", "'rtx-4090'"), COMPARISON("'H100'", "'h100'"),
    "v2 GpuType does not name RTX_4090: when this value moves to v2, use the type name 'rtx-4090', which createGpu sends unchanged",
    "v2 GpuType does not name B200: when this value moves to v2, use the type name 'b200', which createGpu sends unchanged"]);
  // (--suggest-v2 --json only reports; a run without --json writes the comments.)
  expect((await invoke(root, ['--suggest-v2'])).code).toBe(0);
  const lines = readFileSync(join(root, 'app.ts'), 'utf8').split('\n');
  const flagged = lines.indexOf("if (sandbox.gpuType === 'H100' || 'RTX-4090' !== (sandbox.gpuType as string) || sdk.GpuType.RTX_4090) console.log(gpuName);");
  expect(lines.slice(flagged - 3, flagged)).toEqual([`// daytona-v2: ${messages[0]}`, `// daytona-v2: ${messages[1]}`, `// daytona-v2: ${messages[3]}`]);
  expect(lines[lines.indexOf("const same = sandbox.gpuType == 'H100';") - 1]).toBe(`// daytona-v2: ${messages[0]}`);
});

it('suggests the lowercase name for a read of a 0.x GpuType member (as the Python tool)', async () => {
  // Given 0.x GpuType reads outside a converted create: an array, a
  // comparison with a member, and a create that keeps the ordinary form.
  const { report: found } = await report(`${HEADER}const preferred = [GpuType.H100, sdk.GpuType.B200];
const box = await client.create();
const same = box.gpuType === GpuType.H100;
await client.create({ image: 'img', resources: { gpu: 0, gpuType: GpuType.H100 } });
await client.create({ image: 'img', resources: { gpuType: GpuType.B200 } });
console.log(preferred, same);
`);
  // Then each read outside the converted create gets the lowercase name.
  const named = "v2 GpuType is a type, not a value, and its names are lowercase: when this value moves to v2, use the type name 'h100'";
  const unnamed = "v2 GpuType does not name B200: when this value moves to v2, use the type name 'b200', which createGpu sends unchanged";
  expect(found.items.filter(item => item.kind === 'suggestion' && item.suggestion === undefined).map(item => [item.line, item.message]))
    .toEqual([[8, named], [8, unnamed], [10, named], [11, named]]);
});

it('adds no GPU guidance in the default pass', async () => {
  // Given a GPU create and a comparison, upgraded without --suggest-v2.
  const { report: found, root } = await report(`${HEADER}const box = await client.create({ image: 'img', resources: { gpu: 1 } });
console.log(box.gpuType === 'H100');
`, undefined, '--yes');
  // Then nothing mentions v2 GPU types; the code stays on v0.
  const text = readFileSync(join(root, 'app.ts'), 'utf8');
  expect(text).not.toContain('createGpu');
  expect(text).not.toContain('lowercase');
  expect(found.items.some(item => item.message.includes('lowercase'))).toBe(false);
});

it('reads quoted keys of the parameters and the resources as their names', async () => {
  // Given a GPU create whose parameters and resources use quoted keys, a later one replacing an earlier one.
  const found = await creates("await client.create({ image: 'img', 'resources': { gpu: 0, 'gpu': 2, \"gpuType\": GpuType.H100 } });\n");
  // Then the GPU create is suggested with the values the object holds at run time.
  expect(found.map(({ v2 }) => v2)).toEqual(["client.v2.createGpu(image, { region, gpuType: 'h100', gpuCount: 2 })"]);
});

it('keeps $ patterns of a type name in its note as written', async () => {
  // Given a GPU create whose type string holds replacement patterns.
  const found = await creates("await client.create({ image: 'img', resources: { gpuType: \"$&-$'-$$\" } });\n");
  // Then the note quotes the lowercase name unchanged.
  expect(found[0]?.notes.at(-1)).toBe(UNNAMED("$&-$'-$$", "'$&-$\\'-$$'"));
});

it('keeps every line of other suggestions on a statement that also reads a 0.x GpuType member', async () => {
  // Given one statement with two git calls (whose suggestions share lines) and a GpuType read.
  const { root } = await report(`${HEADER}const sandbox = await client.get('id');
const results = await Promise.all([sandbox.git.pull('/repo'), sandbox.git.push('/repo'), Promise.resolve(GpuType.H100)]);
console.log(results);
`);
  // When the comments are written.
  expect((await invoke(root, ['--suggest-v2'])).code).toBe(0);
  const text = readFileSync(join(root, 'app.ts'), 'utf8');
  const lines = text.split('\n');
  const statement = lines.findIndex((line) => line.startsWith('const results = '));
  const block = lines.slice(0, statement).reverse();
  const comments = block.slice(0, block.findIndex((line) => !line.startsWith('// daytona-v2:'))).reverse();
  // Then both git suggestions keep their notes and docs lines, and the GpuType note is written once.
  expect(comments.filter((line) => line.startsWith('// daytona-v2:   docs:')).length).toBe(2);
  expect(comments.filter((line) => line === '// daytona-v2:   differs: Optional arguments move into an options object').length).toBe(2);
  expect(comments.filter((line) => line.includes("use the type name 'h100'")).length).toBe(1);
});

it('flags a comparison in a file that imports the SDK with import = require', async () => {
  // Given a CommonJS-style import of the 0.x SDK and a comparison of a gpuType field with an uppercase name.
  const root = temporaryProject({
    'package.json': '{"dependencies":{"@daytonaio/sdk":"^0.231.1"}}',
    'tsconfig.json': '{"compilerOptions":{"strict":true,"module":"commonjs"}}',
    'app.ts': "import sdk = require('@daytonaio/sdk');\nexport const isH100 = (s: { gpuType: string }) => s.gpuType === 'H100';\nexport const client = new sdk.Daytona();\n",
  });
  const result = await invoke(root, ['--suggest-v2', '--json']);
  expect(result.code, result.errors).toBe(0);
  // Then the comparison is flagged, as in a file with an import declaration.
  const found = (JSON.parse(result.output) as Report).items.filter(item => item.kind === 'suggestion' && item.suggestion === undefined);
  expect(found.map(item => item.message)).toEqual([COMPARISON("'H100'", "'h100'")]);
});

it('reads a local binding named undefined as a count, not as an absent one', async () => {
  // Given a GPU create inside a function whose count parameter is named undefined.
  const found = await creates("export async function run(undefined: number) { await client.create({ image: 'img', resources: { gpu: undefined } }); }\n");
  // Then the GPU create is suggested with that count, as written.
  expect(found.map(({ v2 }) => v2)).toEqual(['client.v2.createGpu(image, { region, gpuCount: undefined })']);
});

it('does not count a local function named require as an SDK import', async () => {
  // Given a file with no SDK import whose own require function names the SDK.
  const root = temporaryProject({
    'package.json': '{"dependencies":{"@daytonaio/sdk":"^0.231.1"}}',
    'tsconfig.json': '{"compilerOptions":{"strict":true,"module":"commonjs"}}',
    'app.ts': "function require(name: string): string { return name; }\nrequire('@daytonaio/sdk');\nexport const isH100 = (s: { gpuType: string }) => s.gpuType === 'H100';\n",
  });
  const result = await invoke(root, ['--suggest-v2', '--json']);
  expect(result.code, result.errors).toBe(0);
  // Then the comparison is not flagged.
  // (The fixture has no installed SDK types, which the tool reports once.)
  expect((JSON.parse(result.output) as Report).items.filter(item => item.kind !== 'types-unresolved')).toEqual([]);
});

it('counts a re-export of the SDK as an SDK import, as the Python tool counts its imports', async () => {
  // Given a file that only re-exports the 0.x SDK and compares a gpuType field with an uppercase name.
  const root = project("export { Daytona } from '@daytonaio/sdk';\nexport const isH100 = (s: { gpuType: string }) => s.gpuType === 'H100';\n");
  const result = await invoke(root, ['--suggest-v2', '--json']);
  expect(result.code, result.errors).toBe(0);
  // Then the comparison is flagged, and nothing else is reported.
  expect((JSON.parse(result.output) as Report).items.filter(item => item.kind !== 'types-unresolved').map(item => item.message))
    .toEqual([COMPARISON("'H100'", "'h100'")]);
});
