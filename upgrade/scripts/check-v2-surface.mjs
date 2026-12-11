#!/usr/bin/env node
/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseArgs } from 'node:util';
import { hasLiteralArguments, hasNoneArguments, hasOptionalArguments, withLiteralArguments, withNamedArguments, withNoneArguments, withoutOptionalArguments } from './optional-arguments.mjs';

const sdkRoot = fileURLToPath(new URL('../../', import.meta.url));

function noteForms(entry, language) {
  // Notes contain partial examples and prose, not compilable call signatures.
  // Check only qualified calls or backticked members on known SDK receivers.
  const roots = {
    client: '{client}', sandbox: '{sandbox}',
    fs: '{sandbox}.fs', git: '{sandbox}.git', process: '{sandbox}.process',
    pty: '{sandbox}.pty', images: '{client}.v2.images',
    handle: '{sandbox}.process.connect("id")',
    session: `{sandbox}.process.${language === 'py' ? 'connect_session' : 'connectSession'}("id")`,
  };
  const forms = new Set();
  for (const note of entry.notes?.[language] ?? []) {
    for (const [, receiver, members] of note.matchAll(/(?<![\w.])(\{(?:client|sandbox)\}|[A-Za-z_]\w*)((?:\.[A-Za-z_]\w*)+)(?=\s*\(|`)/g)) {
      const root = receiver.startsWith('{') ? receiver : Object.hasOwn(roots, receiver) ? roots[receiver] : undefined;
      if (root) forms.add(`${root}${members}`);
    }
  }
  return [...forms];
}

// The mapping's v2 GPU types are the members and values of each SDK's GpuType,
// compared as sets: declaration order is not part of the type.
export function gpuTypeProblems(mapping, root) {
  if (mapping.gpu === undefined) return [];
  const expected = Object.entries(mapping.gpu.v2Types).sort(([left], [right]) => left.localeCompare(right));
  const problems = [];
  const python = readFileSync(resolve(root, 'sdk-python/src/daytona/v2/types.py'), 'utf8');
  const body = /^class GpuType\(str, Enum\):\n([\s\S]*?)(?=^\S|(?![\s\S]))/m.exec(python)?.[1];
  if (body === undefined) problems.push('gpu.v2Types: no GpuType class in sdk-python/src/daytona/v2/types.py');
  else {
    // Every member: any name assigned in the class body, whatever its case; a
    // value that is not a string literal widens the enum, as a non-string arm
    // widens the TypeScript alias.
    const members = [...body.matchAll(/^ {4}([A-Za-z_]\w*)\s*=\s*(.*?)\s*$/gm)];
    const widened = members.filter(([, , value]) => !/^(["'])[^"'\\]*\1$/.test(value));
    if (widened.length) problems.push(`gpu.v2Types: the Python GpuType has members that are not string literals: ${widened.map(([, name, value]) => `${name} = ${value}`).join(', ')}`);
    else {
      const py = members.map(([, name, value]) => [name, value.slice(1, -1)]).sort(([left], [right]) => left.localeCompare(right));
      if (JSON.stringify(py) !== JSON.stringify(expected)) problems.push(`gpu.v2Types: ${JSON.stringify(Object.fromEntries(expected))} is not the Python GpuType ${JSON.stringify(Object.fromEntries(py))}`);
    }
  }
  const typescript = readFileSync(resolve(root, 'sdk-typescript/src/v2/types.ts'), 'utf8');
  // One line or several (`= | 'a' | 'b'`, as SandboxState is written): up to a blank line or the end.
  const alias = /^export type GpuType =([\s\S]*?)(?=\n\s*\n|(?![\s\S]))/m.exec(typescript)?.[1]
    .replace(/\s+/g, ' ').trim().replace(/^\|\s*/, '').replace(/;$/, '').trim();
  // The alias must be a union of string literals only: another arm (`| number`) would widen it.
  const arms = alias?.split('|').map((arm) => arm.trim());
  if (arms === undefined) problems.push('gpu.v2Types: no GpuType alias in sdk-typescript/src/v2/types.ts');
  else if (!arms.every((arm) => /^'[^']*'$/.test(arm))) problems.push(`gpu.v2Types: the TypeScript GpuType is not a union of string literals: ${alias}`);
  else {
    const ts = arms.map((arm) => arm.slice(1, -1)).sort();
    const values = expected.map(([, value]) => value).sort();
    if (JSON.stringify(ts) !== JSON.stringify(values)) problems.push(`gpu.v2Types: ${JSON.stringify(values)} is not the TypeScript GpuType ${JSON.stringify(ts)}`);
  }
  return problems;
}

async function main() {
  const { values } = parseArgs({ options: { mapping: { type: 'string' } } });
  const mapping = JSON.parse(readFileSync(values.mapping ?? new URL('../mapping/mapping.json', import.meta.url), 'utf8'));
  // The existing v0 gate owns the full mapping schema.
  if (!Array.isArray(mapping.suggestions) || mapping.suggestions.some((entry) =>
    typeof entry.id !== 'string' || !entry.v2 || ['py', 'ts'].some((lang) =>
      entry.v2[lang] !== null && typeof entry.v2[lang] !== 'string'))) {
    throw new TypeError('Expected suggestions with id and nullable py/ts v2 forms');
  }
  let checkTsForms;
  let checkTsRewrites;
  try {
    ({ checkTsForms, checkTsRewrites } = await import('./v2-typescript-surface.mjs'));
  } catch (error) {
    if (!(error instanceof Error) || !('code' in error) || error.code !== 'MODULE_NOT_FOUND'
      || !error.message.startsWith("Cannot find module 'typescript'\n")) throw error;
    console.error("Missing TypeScript dependency; run 'npm ci' in sdk-typescript/ first");
    process.exitCode = 1;
    return;
  }
  // A row's forms for a 0.x Dockerfile image and for GPU resources are checked like any other form.
  const rows = mapping.suggestions.flatMap((entry) => [entry,
    ...entry.dockerfileImage === undefined ? [] : [{
      ...entry, id: `${entry.id} (dockerfile image)`, v2: entry.dockerfileImage.v2, notes: entry.dockerfileImage.notes,
    }],
    ...entry.gpu === undefined ? [] : [{ ...entry, id: `${entry.id} (gpu)`, v2: entry.gpu.v2, notes: Object.fromEntries(['py', 'ts'].map((language) =>
      [language, [...entry.gpu.notes[language], ...entry.gpu.dockerfileNotes?.[language] ?? []]])) }],
  ]);
  const notes = rows.flatMap((entry) => ['py', 'ts'].flatMap((language) =>
    noteForms(entry, language).map((form, index) => ({
      ...entry, id: `${entry.id} notes.${language}[${index}]`,
      v2: { py: null, ts: null, [language]: form },
    }))));
  // A form with optional arguments is checked both ways: every argument
  // passed (by its v0 name) and every one left out.
  const forms = rows.flatMap((entry) => {
    const optional = ['py', 'ts'].filter((lang) => entry.v2[lang] !== null && hasOptionalArguments(entry.v2[lang]));
    if (optional.length === 0) return [entry];
    const variant = (render) => Object.fromEntries(['py', 'ts'].map((lang) => [lang, entry.v2[lang] === null ? null : render(entry.v2[lang], lang)]));
    const literals = ['py', 'ts'].some((lang) => entry.v2[lang] !== null && hasLiteralArguments(entry.v2[lang]))
      ? [
        { ...entry, id: `${entry.id} (literal)`, v2: variant((form) => withLiteralArguments(form, '5')) },
        { ...entry, id: `${entry.id} (zero)`, v2: variant((form) => withLiteralArguments(form, '0')) },
      ]
      : [];
    const nones = ['py', 'ts'].some((lang) => entry.v2[lang] !== null && hasNoneArguments(entry.v2[lang]))
      ? [{ ...entry, id: `${entry.id} (none)`, v2: variant((form, lang) => withNoneArguments(form, lang === 'py' ? 'None' : 'null')) }]
      : [];
    return [
      { ...entry, v2: variant(withNamedArguments) },
      { ...entry, id: `${entry.id} (defaults)`, v2: variant(withoutOptionalArguments) },
      ...literals,
      ...nones,
    ];
  });
  const expanded = { ...mapping, suggestions: [...forms, ...notes] };
  const python = spawnSync('python3', [fileURLToPath(new URL('./v2-python-surface.py', import.meta.url)), sdkRoot], {
    input: JSON.stringify(expanded), encoding: 'utf8', maxBuffer: 16 * 1024 * 1024,
  });
  if (python.error) throw python.error;
  if (python.status !== 0) {
    process.stderr.write(python.stderr);
    process.exitCode = 1;
    return;
  }
  const py = JSON.parse(python.stdout);
  const ts = checkTsForms(expanded, sdkRoot);
  // Direct rows' v2 forms (rewrite) and the v2 receivers they are made on.
  const rewrites = checkTsRewrites(mapping, sdkRoot);
  const problems = [...py.problems, ...ts.problems, ...rewrites.problems, ...gpuTypeProblems(mapping, sdkRoot)];
  if (problems.length) {
    console.error(problems.join('\n'));
    process.exitCode = 1;
  } else {
    const count = (language) => mapping.suggestions.filter((entry) => entry.v2[language] !== null).length;
    const direct = mapping.suggestions.filter((entry) => entry.rewrite !== undefined).length;
    console.log(`v2 surface bound: ${count('py')} py forms, ${count('ts')} ts forms${direct ? `, ${direct} direct rewrites` : ''}`);
  }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) await main();
