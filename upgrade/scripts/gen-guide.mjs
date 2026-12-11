#!/usr/bin/env node
/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { readFile, writeFile } from 'node:fs/promises';
import { parseArgs } from 'node:util';
import { withNamedArguments } from './optional-arguments.mjs';

const { values } = parseArgs({ options: { check: { type: 'boolean', default: false } } });
const root = new URL('../', import.meta.url);
const mapping = JSON.parse(await readFile(new URL('mapping/mapping.json', root), 'utf8'));
const cell = (text) => text.replaceAll('|', '\\|').replaceAll('\n', ' ');
const code = (text) => {
  const fence = '`'.repeat(1 + Math.max(0, ...[...text.matchAll(/`+/g)].map(([run]) => run.length)));
  return `${fence}${cell(text)}${fence}`;
};
function receiverName(receiver, language) {
  const metadata = mapping.receivers[receiver];
  if (metadata.parent) return `${receiverName(metadata.parent, language)}.${metadata.attr[language]}`;
  return language === 'py' ? receiver.replace(/[A-Z]/g, (letter) => `_${letter.toLowerCase()}`) : receiver;
}
// Readable section titles for the public guide: the Python and TypeScript
// spellings of the receiver, for example `client.warm_pool` / `client.warmPool`.
function heading(receiver) {
  const py = receiverName(receiver, 'py');
  const ts = receiverName(receiver, 'ts');
  return py === ts ? `\`${ts}\`` : `\`${py}\` / \`${ts}\``;
}

function directRows() {
  const rows = mapping.suggestions.filter((entry) => entry.category === 'direct' && entry.rewrite);
  if (rows.length === 0) return ['No row is direct in this release.'];
  const lines = ['| Language | 0.x call on a v2 object | v2 call |', '| --- | --- | --- |'];
  for (const [language, heading] of [['py', 'Python'], ['ts', 'TypeScript']]) {
    for (const entry of rows) {
      const types = mapping.v2Receivers[entry.rewrite.receiver][language].types;
      const receiver = types.length ? types.join(' / ') : entry.rewrite.receiver;
      const args = Array.from({ length: (entry.rewrite[language].match(/\{\d+\}/g) ?? []).length }, (_, index) => `arg${index}`);
      const after = entry.rewrite[language].replaceAll('{receiver}', 'handle').replace(/\{(\d+)\}/g, 'arg$1');
      lines.push(`| ${heading} | ${code(`handle.${entry.v0[language]}(${args.join(', ')})`)} on ${cell(receiver)} | ${code(after)} |`);
    }
  }
  return lines;
}

// The row for a create whose resources ask for GPUs, with how the GPU types
// and comparisons with uppercase 0.x type names are rendered.
function gpuRow(receiver, entry, language) {
  const gpu = mapping.gpu[language];
  const quote = (text) => (language === 'py' ? JSON.stringify(text) : `'${text}'`);
  const [named, wire] = Object.entries(mapping.gpu.v2Types).find(([name]) => Object.hasOwn(mapping.gpu.v0Types, name));
  const v2Only = Object.entries(mapping.gpu.v2Types).find(([name]) => !Object.hasOwn(mapping.gpu.v0Types, name))?.[1] ?? wire;
  const [unnamed, unnamedWire] = Object.entries(mapping.gpu.v0Types).find(([name]) => !Object.hasOwn(mapping.gpu.v2Types, name));
  const asks = language === 'py' ? `${gpu.resources[0]}(${gpu.count}=..., ${gpu.type}=...)` : `{ ${gpu.parameter}: { ${gpu.count}, ${gpu.type} } }`;
  const notes = [
    `differs; when the resources ask for GPUs (a ${gpu.count} that is not a numeric literal zero such as 0, 0.0 or -0, or a ${gpu.type} and no ${gpu.count}; a numeric literal ${gpu.count} of zero keeps the create above)`,
    ...entry.gpu.notes[language],
    `a ${gpu.count} that is not a literal also gets this note: ${gpu.countAsWritten}`,
    `a whole-number literal ${gpu.count} is written as an integer (2.0 and 2e0 become 2); a literal count v2 refuses (a fraction, a negative number, one beyond the integers a double holds exactly, or a literal that is not a number, such as ${language === 'py' ? 'True or "2"' : "true or '2'"}) is passed as written with a note`,
    ...(entry.gpu.dockerfileNotes?.[language] ?? []).map((note) =>
      `when ${mapping.dockerfileImage[language].parameter} is also ${mapping.dockerfileImage[language].type}.${mapping.dockerfileImage[language].method}(...): ${note}`),
    `${gpu.type}: a 0.x ${gpu.gpuType} member is passed as its lowercase name (${gpu.gpuType}.${named} becomes ${quote(wire)}), and so is a type name string either version knows, in any case (${quote(mapping.gpu.v0Types[named])} becomes ${quote(wire)}, ${quote(v2Only.toUpperCase())} becomes ${quote(v2Only)}); a type v2 ${gpu.gpuType} does not name (${gpu.gpuType}.${unnamed} becomes ${quote(unnamedWire.toLowerCase())}) also gets a note; a type name string neither version knows is passed as written, with the same note; a literal that is not a string (a number, a boolean, ${language === 'py' ? 'None' : 'null'}) is passed as written with a note that v2 refuses it`,
    `${language === 'py' ? 'an == or !=' : 'an ===, !==, == or !='} comparison of an uppercase 0.x type name (${quote(mapping.gpu.v0Types[named])}) with a read of a ${gpu.type} field${language === 'py' ? ' (by name or getattr, or its .value)' : ' (by name or a literal key)'}, and a ${language === 'py' ? 'case of a match' : 'case of a switch'} on such a read, in a file that ${language === 'py' ? 'imports the SDK or loads it with importlib.import_module or __import__' : 'imports, re-exports, requires or import()s the SDK'} gets a suggestion to compare with the lowercase name`,
    `any other read of a 0.x ${gpu.gpuType} member (${gpu.gpuType}.${named}) gets a suggestion to use its lowercase type name when the value moves to v2`,
  ].map(cell).join('; ');
  return `| ${code(`${receiverName(receiver, language)}.${entry.v0[language]}(...)`)} with ${code(asks)} | ${code(withNamedArguments(entry.gpu.v2[language]))} | ${notes} |`;
}

const lines = [
  '<!-- Generated by scripts/gen-guide.mjs from mapping/mapping.json. Do not edit. -->',
  '# Migrate from SDK 0.x to SDK 2.x',
  '',
  '## Upgrade the package and stay on v0',
  '',
  'Upgrading to SDK 2.x does not move your workloads to v2. Use the root client’s',
  '`.v0` namespace to keep calling the v0 platform. Resource imports move to the',
  'v0 module, and so do the shared error classes (`DaytonaError`,',
  '`DaytonaNotFoundError`, …). Client and configuration imports stay at the root.',
  '',
  'The v0 error classes keep the 0.x constructor and fields, and every error the',
  '`.v0` client raises is one of them, so `except` / `catch` code works as before.',
  'The 2.x root error classes are markers that also catch v2 errors but take only a',
  'message and carry no 0.x fields: when you move calls to `.v2`, import the errors',
  'from the root again.',
  '',
  'The root `Daytona()` constructor no longer checks for missing credentials: the',
  'v0 client is built, and a missing API key reported, on the first `.v0` access (a',
  'rejected key still fails on the first request, as in 0.x). If your code wraps',
  'the constructor in `try` to detect missing credentials, access `.v0` inside that',
  '`try`; the upgrade tool marks these constructions with a FIXME.',
  '',
  '| Language | Before | SDK 2.x, same platform |',
  '| --- | --- | --- |',
  '| Python | `daytona.create()` | `daytona.v0.create()` |',
  '| Python | `from daytona import Sandbox` | `from daytona.v0 import Sandbox` |',
  '| TypeScript | `daytona.create()` | `daytona.v0.create()` |',
  "| TypeScript | `import { Sandbox } from '@daytonaio/sdk'` | `import { Sandbox } from '@daytona/sdk/v0'` |",
  '',
  'Install the SDK release you migrate to, with the v0 SDK extra for Python:',
  '`uv add ' + `'${mapping.packages.py.requirement}'\`` + ' and',
  `\`npm install ${mapping.packages.ts.new}@${mapping.packages.ts.range}\`.`,
  'SDK 2.x targets Daytona Cloud. For a custom API URL, stay on SDK 0.x.',
  '',
  'Python only: `DaytonaConfig` is a dataclass in SDK 2.x, not a pydantic model:',
  'replace `model_dump()`/`dict()` with `dataclasses.asdict(cfg)`,',
  '`model_copy()`/`copy()` with `dataclasses.replace(cfg, …)`, and',
  '`model_validate()`/`parse_obj()` with `DaytonaConfig(**data)`.',
  '',
  'Run the migration tool from your project directory:',
  '',
  '```sh',
  'npx @daytona/upgrade  # TypeScript or JavaScript',
  'uvx daytona-upgrade  # Python',
  '```',
  '',
  'Each tool release migrates to the SDK release of the same version. The commands above',
  'run the latest stable release; to migrate to another SDK release, run the tool release',
  'of that version, e.g. `npx @daytona/upgrade@X.Y.Z` or `uvx daytona-upgrade@X.Y.Z`.',
  'With the `daytona` CLI installed, `daytona upgrade [path] [options...]` runs the tool',
  'that matches the project (both, for a project with both languages). A release CLI runs',
  'the newest tool release of its major at or below its version; a pre-release CLI',
  '(`X.Y.Z-alpha.N`) runs the newest pre-release of its own `X.Y.Z` at or below its',
  'version; a development build runs the latest release. The tool\'s options are passed',
  'through unchanged; `-h` / `--help` print the command\'s own help, and the CLI\'s global',
  'flags (`--api-key`, `--profile`, `-o`, ...) are refused, except `-y` / `--yes`.',
  '',
  'The TypeScript tool also migrates the script blocks of Vue, Svelte and Astro components',
  'and leaves their markup unchanged. A component whose Daytona client or its results could',
  'reach markup or other code is left unchanged with an `unsupported-file` item to migrate by hand.',
  '',
  'The tools update dependencies and proven client calls. Review each',
  '`FIXME(daytona-upgrade)` item before running the result.',
  '',
  '## Move a workflow to v2',
  '',
  'Move one sandbox workflow at a time. Do not mix v0 and v2 handles within a',
  'workflow. Run either tool with `--suggest-v2` to add suggestions without',
  'rewriting calls or dependencies. Use `--remove-suggestions` to remove them.',
  '',
  '<a id="direct"></a>',
  '',
  '### Direct rows',
  '',
  'A row marked `direct` in the tables below has a v2 call that behaves the',
  'same as the 0.x call (same effect, arguments and result, nothing to note)',
  'and is mechanically writable from it: only the receiver and the positional',
  'arguments carry over. A call that passes an argument by keyword is not',
  'covered: pass it positionally (Python `write_stdin(data, /)` takes it only',
  'that way). The suggestions show its v2 form without notes. On a v2 object, the',
  '0.x call is written as:',
  '',
  ...directRows(),
  '',
  'Every other row is `differs` (the v2 call differs in arguments, result or',
  'behaviour: read its notes) or `none` (no v2 equivalent).',
  '',
  '<a id="data"></a>',
  '',
  '### What does not carry over to v2',
  '',
  ...mapping.dataTraps.map(({ text }) => `- ${text}`),
  '',
  'In the tables, `{client}` is the root client (for example, `daytona`), and',
  '`{sandbox}` is a v2 sandbox. Other identifiers stand for your values or handles.',
  'The call forms show arguments to review, not automatic replacements. In Python,',
  'await async operations, but not synchronous handle-binding calls. Sync clients',
  'use the same method names.',
  'In TypeScript, await asynchronous calls. `none` means no equivalent SDK method;',
  'the notes describe an alternative where one exists.',
  '',
];

for (const [receiver, metadata] of Object.entries(mapping.receivers)) {
  const entries = mapping.suggestions.filter((entry) => entry.receiver === receiver);
  if (entries.length === 0) continue;
  const anchors = new Set(entries.map(({ anchor }) => anchor));
  if (anchors.size !== 1) throw new TypeError(`${receiver}: expected one section anchor`);
  lines.push(`<a id="${entries[0].anchor}"></a>`, `## ${heading(receiver)}`, '');
  for (const note of metadata.notes ?? []) lines.push(note, '');
  for (const [language, heading] of [['py', 'Python'], ['ts', 'TypeScript']]) {
    const rows = entries.filter((entry) => entry.v0[language] !== null);
    if (rows.length === 0) continue;
    lines.push(`### ${heading}`, '', '| v0 call | v2 equivalent | Notes |', '| --- | --- | --- |');
    for (const entry of rows) {
      const before = `${receiverName(receiver, language)}.${entry.v0[language]}(...)`;
      const after = entry.v2[language] === null ? 'None' : code(withNamedArguments(entry.v2[language]));
      const notes = [entry.v2[language] === null ? 'none' : entry.category, ...entry.notes[language]].map(cell).join('; ');
      lines.push(`| ${code(before)} | ${after} | ${notes} |`);
      const dockerfile = entry.dockerfileImage;
      if (dockerfile && dockerfile.v2[language] !== null) {
        const proof = mapping.dockerfileImage[language];
        const variantBefore = `${receiverName(receiver, language)}.${entry.v0[language]}(...)`;
        const variantNotes = [`differs; when ${proof.parameter} is ${proof.type}.${proof.method}(...)`, ...dockerfile.notes[language]].map(cell).join('; ');
        lines.push(`| ${code(variantBefore)} with ${code(`${proof.type}.${proof.method}(...)`)} | ${code(withNamedArguments(dockerfile.v2[language]))} | ${variantNotes} |`);
      }
      if (entry.gpu && entry.gpu.v2[language] !== null) lines.push(gpuRow(receiver, entry, language));
    }
    lines.push('');
  }
}

const output = new URL('MIGRATION.md', root);
const rendered = `${lines.join('\n').trimEnd()}\n`;
if (values.check) {
  let committed;
  try {
    committed = await readFile(output, 'utf8');
  } catch (error) {
    if (!(error instanceof Error) || !('code' in error) || error.code !== 'ENOENT') throw error;
  }
  if (committed !== rendered) {
    console.error('MIGRATION.md is stale; run node upgrade/scripts/gen-guide.mjs');
    process.exitCode = 1;
  } else console.log('MIGRATION.md is up to date');
} else {
  await writeFile(output, rendered);
  console.log(`Generated MIGRATION.md (${mapping.suggestions.length} suggestions)`);
}
