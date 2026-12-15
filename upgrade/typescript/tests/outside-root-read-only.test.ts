/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { lstatSync, mkdirSync, readdirSync, readFileSync, readlinkSync, symlinkSync, writeFileSync } from 'node:fs';
import { join, relative, sep } from 'node:path';
import { expect, it } from 'vitest';
import { installFakeSdk, invoke, temporaryProject } from './helpers.js';

const marker = 'outside-root-marker';
const client = "import { Daytona } from '@daytonaio/sdk'; new Daytona().create();\n";
const manifest = JSON.stringify({ dependencies: { '@daytonaio/sdk': '0.224.0' } });
const outsideFiles: Readonly<Record<string, string>> = {
  'file.ts': `// ${marker}\n${client}`,
  'package.json': JSON.stringify({ name: marker, dependencies: { '@daytonaio/sdk': '0.224.0' } }),
};

function reference(kind: string, root: string, outside: string, name: string): string {
  if (kind === 'relative') return relative(root, join(outside, name)).split(sep).join('/');
  if (kind === 'absolute') return join(outside, name);
  if (kind === 'file-symlink') {
    mkdirSync(join(root, 'vendor'));
    symlinkSync(join(outside, name), join(root, 'vendor', name));
    return `vendor/${name}`;
  }
  symlinkSync(outside, join(root, 'linked'), 'dir');
  return `linked/${name}`;
}
function snapshot(root: string, outside: string): unknown {
  const links = Object.fromEntries(['vendor', '.'].flatMap(directory => {
    try { return readdirSync(join(root, directory)).map(name => join(root, directory, name)); }
    catch { return []; }
  }).filter(path => lstatSync(path).isSymbolicLink()).map(path => [path, readlinkSync(path)]));
  return { links, outside: Object.fromEntries(readdirSync(outside).map(name => [name, readFileSync(join(outside, name), 'utf8')])) };
}

const cases = (kinds: readonly string[]): readonly { selector: string; kind: string; name: string }[] =>
  ['dotenv', 'include', 'script'].flatMap(selector =>
    kinds.flatMap(kind => Object.keys(outsideFiles).map(name => ({ selector, kind, name }))));
const unchanged = async ({ selector, kind, name }: { selector: string; kind: string; name: string }): Promise<void> => {
  // Given a project whose Compose selection names a file outside its root.
  const outside = temporaryProject(outsideFiles);
  const root = temporaryProject({ 'app.ts': client, 'package.json': manifest });
  installFakeSdk(root);
  const path = reference(kind, root, outside, name);
  const files = selector === 'dotenv' ? { '.env': `COMPOSE_FILE=${path}\n` }
    : selector === 'include' ? { 'compose.yaml': `include:\n  - path: ${path}\nservices: {app: {image: app}}\n` }
    : { 'package.json': JSON.stringify({ ...JSON.parse(manifest), scripts: { start: `docker compose -f ${path} up` } }) };
  for (const [file, text] of Object.entries(files)) writeFileSync(join(root, file), text);
  const before = snapshot(root, outside);
  // When the tool previews and then applies the migration.
  for (const flags of [['--print'], ['--dry'], []]) {
    const result = await invoke(root, flags);
    // Then no outside content or path is printed (beyond the project's own script
    // naming it) and no outside file is written.
    const shownText = (result.output + result.errors).replaceAll(`docker compose -f ${path} up`, '');
    expect(shownText).not.toContain(marker);
    for (const shown of [path, relative(root, join(outside, name)).split(sep).join('/')]) expect(shownText).not.toContain(shown);
    expect(snapshot(root, outside)).toEqual(before);
  }
  // And the project's own source is still migrated.
  expect(readFileSync(join(root, 'app.ts'), 'utf8')).not.toBe(client);
};

it.each(cases(['relative', 'absolute']))('leaves $name outside the root unchanged when $selector names it ($kind)', unchanged);
it.skipIf(process.platform === 'win32').each(cases(['file-symlink', 'directory-symlink']))(
  'leaves $name outside the root unchanged when $selector names it ($kind)', unchanged);
