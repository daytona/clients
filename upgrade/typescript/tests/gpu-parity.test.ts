/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Both migration tools report the same GPU suggestions for the same 0.x code:
// upgrade/mapping/gpu-parity-cases.json holds the cases both suites run.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, it } from 'vitest';
import type { Report } from '../src/model.js';
import { loadMapping } from '../src/mapping.js';
import { invoke, temporaryProject } from './helpers.js';

type Count = string | { readonly py: string; readonly ts: string };
type Outcome =
  | { readonly comparison: string }
  | { readonly read: string }
  | { readonly create: 'plain' }
  | { readonly create: 'gpu'; readonly type?: string | readonly string[] | { readonly asWritten: Text }; readonly count?: Count; readonly notes: readonly Note[] };
type Text = string | { readonly py: string; readonly ts: string };
type Note = string | { readonly unnamed: string; readonly value: string } | { readonly countInvalid: Text } | { readonly typeInvalid: Text };
const ts = (text: Text): string => typeof text === 'string' ? text : text.ts;
type Case = { readonly name: string; readonly sdk?: boolean; readonly python?: string; readonly py: string; readonly ts: string; readonly expect: readonly Outcome[] };

const here = fileURLToPath(new URL('.', import.meta.url));
const cases = (JSON.parse(readFileSync(join(here, '../../mapping/gpu-parity-cases.json'), 'utf8')) as { readonly cases: readonly Case[] }).cases;
const HEADER = `import { Daytona, GpuType, Image } from '@daytonaio/sdk';
import * as sdk from '@daytonaio/sdk';
declare const count: number;
declare const kind: GpuType;
declare const big: boolean;
declare const gpuName: string;
const client = new Daytona();
`;
const quoted = (value: string): string => `'${value}'`;
const fill = (template: string, values: Readonly<Record<string, string>>): string =>
  template.replace(/\{(\w+)\}/g, (placeholder, name: string) => values[name] ?? placeholder);

function expected(found: Case): string[] {
  const mapping = loadMapping();
  const gpu = mapping.gpu;
  const entry = mapping.suggestions.find(({ id }) => id === 'client.create');
  if (gpu === undefined || entry?.gpu === undefined) throw new Error('no GPU mapping');
  return found.expect.map((outcome) => {
    if ('comparison' in outcome) return fill(gpu.ts.comparison, { literal: quoted(outcome.comparison), lower: quoted(outcome.comparison.toLowerCase()) });
    if ('read' in outcome) {
      const v0 = gpu.v0Types[outcome.read] ?? outcome.read;
      const v2 = gpu.v2Types[outcome.read];
      return fill(v2 === undefined ? gpu.ts.unnamedRead : gpu.ts.memberRead, { name: outcome.read, v0: quoted(v0), value: quoted(v2 ?? v0.toLowerCase()) });
    }
    if (outcome.create === 'plain') return 'create: client.v2.create(image, { region })';
    let args = '';
    const type = outcome.type;
    if (type !== undefined) {
      args += `, gpuType: ${typeof type === 'string' ? quoted(type) : Array.isArray(type) ? `[${type.map(quoted).join(', ')}]` : ts((type as { readonly asWritten: Text }).asWritten)}`;
    }
    if (outcome.count !== undefined) args += `, gpuCount: ${typeof outcome.count === 'string' ? outcome.count : outcome.count.ts}`;
    const notes = [...entry.gpu?.notes.ts ?? [], ...outcome.notes.includes('dockerfile') ? entry.gpu?.dockerfileNotes?.ts ?? [] : []]
      .map((note) => note.replaceAll('{client}', 'client'));
    for (const note of outcome.notes) {
      if (typeof note !== 'string' && 'countInvalid' in note) notes.push(fill(gpu.ts.countInvalid, { count: ts(note.countInvalid) }));
      else if (typeof note !== 'string' && 'typeInvalid' in note) notes.push(fill(gpu.ts.typeInvalid, { value: ts(note.typeInvalid) }));
      else if (typeof note !== 'string') notes.push(fill(gpu.ts.unnamed, { name: note.unnamed, value: quoted(note.value) }));
      else if (note === 'asWritten') notes.push(gpu.ts.asWritten);
      else if (note === 'countAsWritten') notes.push(gpu.ts.countAsWritten);
      else if (note !== 'dockerfile') throw new Error(`${found.name}: unknown note ${note}`);
    }
    return `create: client.v2.createGpu(image, { region${args} }) ${JSON.stringify(notes)}`;
  }).sort();
}

async function reported(found: Case): Promise<string[]> {
  const header = found.sdk === false ? '' : HEADER;
  const root = temporaryProject({
    'package.json': '{"type":"module","dependencies":{"@daytonaio/sdk":"^0.231.1"}}',
    'tsconfig.json': '{"compilerOptions":{"strict":true,"module":"NodeNext","moduleResolution":"NodeNext"}}',
    'app.ts': `${header}declare const box: { gpuType: string };\n${found.ts}\n`,
  });
  const result = await invoke(root, ['--suggest-v2', '--json']);
  expect(result.code, result.errors).toBe(0);
  const report = JSON.parse(result.output) as Report;
  // Every item counts: one the case does not expect fails it. The one exception is the
  // project-wide note that the fixture has no installed SDK types, which no case is about.
  return report.items.filter((item) => item.kind !== 'types-unresolved').map((item) => {
    if (item.kind !== 'suggestion') return `${item.kind}: ${item.message}`;
    if (item.suggestion === undefined) return item.message;
    if (item.suggestion.id !== 'client.create') return `${item.suggestion.id}: ${String(item.suggestion.v2)}`;
    const text = `create: ${String(item.suggestion.v2)}`;
    return text.includes('createGpu') ? `${text} ${JSON.stringify(item.suggestion.notes)}` : text;
  }).sort();
}

it.each(cases.map((found) => [found.name, found] as const))('reports %s as the Python tool does', async (_name, found) => {
  // Given one 0.x statement of the shared cases.
  // When the TypeScript tool suggests v2 for it.
  // Then it reports exactly what the case expects of both tools.
  expect(await reported(found)).toEqual(expected(found));
});
