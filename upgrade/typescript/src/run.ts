/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { existsSync, readFileSync, statSync } from 'node:fs';
import { isUtf8 } from 'node:buffer';
import { createInterface } from 'node:readline/promises';
import { relative } from 'node:path';
import { Node, SyntaxKind, ts } from 'ts-morph';
import type { SourceFile } from 'ts-morph';
import type { Change, Edit, Item, Mapping, Options, Report } from './model.js';
import { assertNever, UpgradeError } from './model.js';
import { walk, analysisFiles, ignoredSources, projects, installCommand, relativePath, text } from './discovery.js';
import { registerOriginal } from './edits.js';
import { configs, findConfigs, UNRESOLVED_CONFIG } from './config.js';
import { upgrade } from './upgrade.js';
import { suggest, removeSuggestionLines } from './suggestions.js';
import { suggestionCommentEdits } from './comment-tokens.js';
import { ComponentPaths, componentEdits, componentFile, componentSources, editedComponent } from './components.js';
import type { ComponentSource, Range } from './components.js';
import { componentEscape } from './component-escapes.js';
import { Receivers } from './receivers.js';
import { manifests } from './manifests.js';
import { dependencyScopeItem } from './dependency-scope.js';
import { scan } from './scans.js';
import { gitSafety } from './safety.js';
import { hasDaytonaImport } from './bindings.js';
import { writeChanges } from './write-changes.js';
import { ENV_CUSTOM_URL, sourceEnvUrls } from './env-api-url.js';
import { ReadFailures } from './read-failures.js';
import { sourceSupport } from './source-support.js';
import { skippedSourceUrls } from './source-safety.js';
import { dependencyPackageNames, workspacePackageNames } from './workspace-names.js';
import { registerProjectDependencies } from './project-modules.js';
import { configConflictItems } from './config-ownership.js';
import { registerDaytonaEvidence } from './project-daytona.js';
import { environmentLoads } from './environment-loads.js';
import { environmentFileReferences } from './environment-file-references.js';
import { version } from './sdk-target.js';
import { ancestorDeclarations, checkV0Version } from './v0-version.js';

export { version } from './sdk-target.js';
export const COMPONENT_ESCAPE = 'this component was left unchanged: it is migrated only when every Daytona import and client, and every value read from one, stays inside its script blocks. Migrate it manually.';
export function emptyReport(options: Options): Report {
  return { tool: 'daytona-upgrade', version: version(), language: 'ts', mode: options.mode, root: options.root,
    dryRun: options.dry || options.print || (options.mode === 'suggest-v2' && options.json),
    changedFiles: [], dependencies: [], items: [], nextSteps: [] };
}
export type RunResult = { readonly report: Report; readonly changes: readonly Change[]; readonly code: number };
export async function run(options: Options, mapping: Mapping): Promise<RunResult> {
  const base = emptyReport(options);
  if (!existsSync(options.root)) {
    return { report: { ...base, refused: { reason: 'bad-arguments', message: `Path does not exist: ${options.root}` } }, changes: [], code: 2 };
  }
  if (!statSync(options.root).isDirectory()) {
    return { report: { ...base, refused: { reason: 'bad-arguments', message: 'Project path is a file; pass the directory that contains it (the project root).' } }, changes: [], code: 2 };
  }
  const safety = base.dryRun ? {} : gitSafety(options.root, options.force);
  if (safety.refusal) return { report: { ...base, refused: safety.refusal }, changes: [], code: 2 };
  const failures = new ReadFailures(options.root);
  const readContext = { root: options.root, failures };
  const files = walk(options.root, failures);
  const ignored = ignoredSources(files, options.root);
  // ts-morph canonicalizes literal POSIX backslashes too. Analyze the other
  // files, but block writes rather than silently skip a potential custom URL.
  const unsupportedPaths: Item[] = process.platform === 'win32' ? [] : files
    .filter(file => file.includes('\\') && /(?:\.(?:[cm]?[jt]sx?)|(?:ts|js)config\.json)$/.test(file))
    .map(file => ({ file: relative(options.root, file), line: 0, column: 0, kind: 'unsupported-file',
      message: 'Cannot analyze a POSIX path containing a backslash; rename the file or directory before retrying.' }));
  const selected = analysisFiles(files, readContext);
  const skippedFiles = new Set(selected.skippedFiles);
  const ignoredDaytona = new Set([...ignored].filter(file => !skippedFiles.has(file) && /daytona/i.test(text(file, failures))));
  // Script blocks of Vue, Svelte and Astro components are analyzed as in-memory sources.
  const components = selected.files.filter(file => componentFile.test(file) && (process.platform === 'win32' || !file.includes('\\')))
    .flatMap(file => {
      const input = text(file, failures);
      return failures.has(file) ? [] : componentSources(file, input) ?? [];
    });
  const componentPaths = new ComponentPaths();
  const componentByPath = new Map<string, ComponentSource>(components.map(component => {
    componentPaths.add(relativePath(options.root, component.path), relativePath(options.root, component.component));
    return [process.platform === 'win32' ? component.path.replaceAll('\\', '/') : component.path, component];
  }));
  const ownerPath = (path: string): string => componentByPath.get(path)?.component ?? path;
  const loadedGroups = projects(options.root, selected.files.filter(file => process.platform === 'win32' || !file.includes('\\')), failures,
    components.map(component => ({ path: component.path, text: component.masked, owner: component.component })));
  // Safety-only files must not enter the rewrite projects' cross-file binding indexes.
  const safetyGroups = options.mode === 'upgrade'
    ? projects(options.root, selected.skippedFiles.filter(file => (process.platform === 'win32' || !file.includes('\\')) &&
      /daytona/i.test(text(file, failures))), failures) : [];
  const originals = new Map(loadedGroups.flatMap(group => group.sources.map(source => {
    const original = componentByPath.get(source.getFilePath())?.masked ?? text(source.getFilePath(), failures);
    registerOriginal(source, original);
    return [source.getFilePath(), original] as const;
  })));
  const excludedSources = new Set<string>();
  const conflicts = configConflictItems(loadedGroups, options.root);
  for (const group of loadedGroups) for (const source of group.sources) {
    if (conflicts.some(conflict => conflict.file === relativePath(options.root, source.getFilePath()))) excludedSources.add(source.getFilePath());
  }
  const workspaceNames = workspacePackageNames(files, readContext);
  const dependencyNames = dependencyPackageNames(files, readContext);
  for (const group of [...loadedGroups, ...safetyGroups]) registerProjectDependencies(group.project, dependencyNames);
  let blockingParseErrors = false;
  const parseErrors: Item[] = loadedGroups.flatMap(group => group.sources.flatMap(source => {
    const support = sourceSupport(source, options.root, workspaceNames);
    if (!support.supported) excludedSources.add(source.getFilePath());
    // A component whose script does not parse keeps the unsupported-file review
    // of its Daytona imports (scans below) and blocks nothing.
    if (componentByPath.has(source.getFilePath())) return [];
    blockingParseErrors ||= support.blocking;
    return support.items;
  }));
  const groups = loadedGroups.map(group => ({ ...group,
    sources: group.sources.filter(source => !excludedSources.has(source.getFilePath())) }));
  const componentRanges = new Map<string, Range[]>();
  for (const group of groups) for (const source of group.sources) {
    const component = componentByPath.get(source.getFilePath());
    if (component) componentRanges.set(component.component, [...(componentRanges.get(component.component) ?? []), ...component.blocks]);
  }
  const dependency = manifests(files, mapping, readContext);
  registerDaytonaEvidence(loadedGroups.map(group => group.project), [...loadedGroups, ...safetyGroups].flatMap(group => group.sources),
    dependency.dependencyDirectories.size > 0);
  const environmentContext = { mapping, dropApiUrl: options.dropApiUrl };
  const loads = options.mode === 'upgrade' ? environmentLoads([...loadedGroups, ...safetyGroups].flatMap(group => group.sources), readContext) : undefined;
  const references = options.mode === 'upgrade' ? environmentFileReferences(files,
    [...loadedGroups, ...safetyGroups].flatMap(group => group.sources), { ...readContext, ...environmentContext }) : undefined;
  const envFiles = new Set([...(loads?.files ?? []), ...(references?.files ?? [])]);
  const loadItems = [...new Map([...(loads?.items ?? []), ...(references?.items ?? [])].map(item =>
    [JSON.stringify(item), item])).values()];
  const items: Item[] = [...unsupportedPaths, ...selected.items, ...parseErrors, ...conflicts, ...(options.mode === 'upgrade' ? [...dependency.items,
    ...loadItems, ...scan([...new Set([...files, ...envFiles, ...(references?.composeFiles ?? [])])], readContext,
      { ...environmentContext, envFiles, composeFiles: references?.composeFiles ?? new Set(), componentRanges })] : [])];
  if (options.mode === 'upgrade') for (const group of loadedGroups) for (const source of group.sources) {
    items.push(...sourceEnvUrls(source, options.root, environmentContext));
    if (conflicts.some(conflict => conflict.file === relativePath(options.root, source.getFilePath()))) {
      items.push(...configs(source, mapping, { root: options.root, dropApiUrl: options.dropApiUrl }).items
        .filter(item => item.kind === 'custom-api-url'));
    }
  }
  if (options.mode === 'upgrade') for (const group of safetyGroups) for (const source of group.sources) {
    items.push(...skippedSourceUrls(source, options.root, environmentContext));
  }
  const changes: Change[] = options.mode === 'upgrade' ? [...dependency.changes] : [];
  let found = dependency.found;
  const rewrittenSources = new Set<string>();
  const reportedOutsideProviders = new Set<string>();
  const unresolvedFiles: string[] = [];
  const configObjects = groups.flatMap(group => group.sources.flatMap(source => findConfigs(source, mapping)));
  const sources = new Set(groups.flatMap(group => group.sources.filter(source => !ignored.has(ownerPath(source.getFilePath())))));
  // The files this run analyzes and may rewrite: walked, not skipped,
  // generated, Git-ignored or excluded, and under the root.
  const migratedPaths = new Set<string>([...sources].map(source => source.getFilePath()));
  const componentChanges = new Map<ComponentSource, readonly Edit[]>();
  const failedComponents = new Set<string>();
  const componentSourceFiles = new Map<string, SourceFile[]>();
  for (const group of groups) {
    for (const source of group.sources) {
      let unresolved = false;
      const importsDaytona = hasDaytonaImport(source, mapping);
      found ||= importsDaytona;
      for (const literal of [...source.getDescendantsOfKind(SyntaxKind.StringLiteral), ...source.getDescendantsOfKind(SyntaxKind.NoSubstitutionTemplateLiteral)]) {
        if (![...mapping.v0Modules.ts.old, mapping.v0Modules.ts.v0].includes(literal.getLiteralValue())) continue;
        const parent = literal.getParent();
        if (Node.isImportDeclaration(parent)) {
          const bindings = [parent.getDefaultImport(), parent.getNamespaceImport(),
            ...parent.getNamedImports().map(specifier => specifier.getAliasNode() ?? specifier.getNameNode())].filter(Node.isIdentifier);
          // An unused import needs no receiver/type fallback, even without node_modules.
          if (bindings.length && bindings.every(binding => {
            const symbol = binding.getSymbol();
            // A local use already proves this import is used. Avoid asking the
            // language service to search the entire project for every holder.
            const usedLocally = symbol !== undefined && source.getDescendantsOfKind(SyntaxKind.Identifier).some(reference =>
              reference.getFirstAncestorByKind(SyntaxKind.ImportDeclaration) !== parent && reference.getSymbol() === symbol);
            return !usedLocally && binding.findReferencesAsNodes().every(reference =>
              reference.getFirstAncestorByKind(SyntaxKind.ImportDeclaration) === parent);
          })) continue;
        }
        if (!ts.resolveModuleName(literal.getLiteralValue(), source.getFilePath(), group.project.getCompilerOptions(), ts.sys).resolvedModule) unresolved = true;
      }
      const before = originals.get(source.getFilePath()) ?? source.getFullText();
      const component = componentByPath.get(source.getFilePath());
      let after: string;
      let edits: readonly Edit[] = [];
      switch (options.mode) {
        case 'upgrade': {
          const result = upgrade(source, mapping, { ...options, sources, workspaceNames, reportedOutsideProviders, configObjects: [...new Map(configObjects
            .filter(object => object.getSourceFile().getFilePath() === source.getFilePath())
            .map(object => [object.getStart(), object])).values()] });
          after = result.after; edits = result.edits; items.push(...result.items); break;
        }
        case 'suggest-v2': {
          const result = suggest(source, mapping, options.root);
          after = result.after; edits = result.edits; items.push(...result.items); break;
        }
        case 'remove-suggestions':
          if (component) edits = suggestionCommentEdits(source);
          after = component ? before : removeSuggestionLines(source);
          found ||= after !== source.getFullText() || edits.length > 0; break;
        default: assertNever(options.mode);
      }
      if (component) componentSourceFiles.set(component.component, [...(componentSourceFiles.get(component.component) ?? []), source]);
      if (component) {
        const moved = after === before && options.mode !== 'remove-suggestions' ? [] : componentEdits(component, edits);
        if (moved === undefined) failedComponents.add(component.component);
        else if (moved.length) componentChanges.set(component, moved);
        const file = relativePath(options.root, component.component);
        if (unresolved && options.mode !== 'remove-suggestions' && !ignored.has(component.component) && !unresolvedFiles.includes(file)) unresolvedFiles.push(file);
        continue;
      }
      if (before.startsWith('\uFEFF') && !after.startsWith('\uFEFF')) after = '\uFEFF' + after;
      if (after !== before && ignored.has(source.getFilePath())) ignoredDaytona.add(source.getFilePath());
      if (after !== before && !ignored.has(source.getFilePath())) {
        changes.push({ file: source.getFilePath(), before, after });
        if (options.mode === 'upgrade') rewrittenSources.add(source.getFilePath());
      }
      if (unresolved && options.mode !== 'remove-suggestions' && !ignored.has(source.getFilePath())) unresolvedFiles.push(relativePath(options.root, source.getFilePath()));
    }
  }
  // Markup is never rewritten: a component with planned edits is migrated only
  // when its Daytona imports and clients provably stay inside its scripts.
  const escaped = new Set<string>();
  if (options.mode === 'upgrade') {
    const receivers = new Receivers(mapping, workspaceNames);
    const planned = new Set([...[...componentChanges.keys()].map(component => component.component), ...failedComponents]);
    for (const file of planned) {
      const component = components.find(entry => entry.component === file);
      if (!component) continue;
      const escape = componentEscape(component, componentSourceFiles.get(file) ?? [], receivers, mapping, path => migratedPaths.has(path));
      if (!escape) continue;
      const before = component.text.slice(0, escape.offset).split(/\r\n|[\n\r\u2028\u2029]/u);
      items.push({ file: relativePath(options.root, file), line: 0, column: 0, kind: 'unsupported-file',
        message: `\`${escape.name}\` ${escape.reason} (line ${before.length}, column ${(before.at(-1)?.length ?? 0) + 1}); ${COMPONENT_ESCAPE}` });
      escaped.add(file);
      failedComponents.delete(file);
    }
  }
  const editsByComponent = new Map<string, { readonly text: string; readonly edits: Edit[] }>();
  for (const [component, edits] of componentChanges) {
    if (escaped.has(component.component)) continue;
    const entry = editsByComponent.get(component.component) ?? { text: component.text, edits: [] };
    entry.edits.push(...edits);
    editsByComponent.set(component.component, entry);
  }
  for (const [file, entry] of editsByComponent) {
    if (failedComponents.has(file)) continue;
    const after = editedComponent(entry.text, entry.edits);
    if (after === undefined) failedComponents.add(file);
    else if (after !== entry.text && ignored.has(file)) ignoredDaytona.add(file);
    else if (after !== entry.text) {
      changes.push({ file, before: entry.text, after });
      if (options.mode === 'upgrade') rewrittenSources.add(file);
    }
  }
  for (const file of failedComponents) items.push({ file: relativePath(options.root, file), line: 0, column: 0, kind: 'unsupported-file',
    message: 'Cannot apply the planned edits inside this component\'s script blocks; no files were written. Migrate its script manually, then rerun.' });
  const ignoredPaths = [...ignoredDaytona].map(file => relativePath(options.root, file)).sort();
  const ignoredList = ignoredPaths.slice(0, 5).join(', ') + (ignoredPaths.length > 5 ? ` and ${ignoredPaths.length - 5} more` : '');
  if (ignoredPaths.length) items.push({ file: ignoredPaths[0] ?? '.', line: 0, column: 0, kind: 'fixme',
    message: `${ignoredPaths.length} Git-ignored source file${ignoredPaths.length === 1 ? ' mentions Daytona or would change but was' : 's mention Daytona or would change but were'} not changed: ${ignoredList}; review ${ignoredPaths.length === 1 ? 'it or its generator' : 'them or their generators'}.` });
  if (unresolvedFiles.length) items.push({ file: unresolvedFiles[0] ?? '', line: 0, column: 0, kind: 'types-unresolved',
    message: `Daytona types could not be resolved in ${unresolvedFiles.length} file${unresolvedFiles.length === 1 ? '' : 's'}; using syntactic fallback. Install dependencies for stronger analysis.` });
  for (const rewrittenSource of rewrittenSources) {
    const item = dependencyScopeItem(options.root, rewrittenSource, dependency.dependencyDirectories, mapping.packages.ts.range);
    if (item && !items.some(existing => existing.kind === item.kind && existing.file === item.file)) items.push(item);
  }
  const invalidEditedFiles: Item[] = changes.filter(change => {
    const bytes = failures.read(change.file, () => readFileSync(change.file));
    return bytes !== undefined && !isUtf8(bytes);
  }).map(change => {
    const file = relativePath(options.root, change.file);
    return { file, line: 0, column: 0, kind: 'unsupported-file',
      message: `${file} is not valid UTF-8; convert it to UTF-8, then rerun.` };
  });
  items.push(...failures.items);
  for (const [index, entry] of items.entries()) items[index] = componentPaths.item(entry);
  if (blockingParseErrors || items.some(item => item.kind === 'private-import' ||
    item.kind === 'unsupported-file' && !selected.items.includes(item) && !parseErrors.includes(item))) found = true;
  if (items.some(item => item.kind === 'custom-api-url')) {
    const knownCustom = items.some(item => item.kind === 'custom-api-url' && item.message !== UNRESOLVED_CONFIG);
    const environmentRefusal = items.some(item => item.kind === 'custom-api-url' && item.message === ENV_CUSTOM_URL) &&
      !items.some(item => item.kind === 'custom-api-url' && item.message !== ENV_CUSTOM_URL && item.message !== UNRESOLVED_CONFIG);
    return { changes: [], code: 2, report: { ...base, items,
      nextSteps: knownCustom ? [] : ['rerun with --drop-api-url if every DaytonaConfig targets Daytona Cloud'],
      refused: { reason: 'custom-api-url', message: knownCustom
        ? (environmentRefusal ? ENV_CUSTOM_URL : 'SDK 2.x targets Daytona Cloud. For a custom API URL, stay on SDK 0.x.') + ' No files were written.'
        : 'Cannot verify that every DaytonaConfig targets Daytona Cloud. If they do, rerun with --drop-api-url; for a custom API URL, stay on SDK 0.x. No files were written.' } } };
  }
  const v0 = options.mode === 'upgrade' && found
    ? checkV0Version(options.root, dependency.declared.length ? dependency.declared : ancestorDeclarations(options.root, mapping.packages.ts.old),
      mapping.v0Version, options.allowNewerV0 ?? false) : { warnings: [] };
  const warnings = v0.warnings.length ? { warnings: v0.warnings } : {};
  if (v0.refusal !== undefined) return { changes: [], code: 2, report: { ...base, items, ...warnings, refused: { reason: 'newer-v0', message: v0.refusal } } };
  // A custom API URL (above) refuses with exit 2 before unsupported files exit 1.
  // Like overlapping edits in an ordinary source, edits that cannot be placed
  // in a component's script blocks fail the run before anything is written.
  if (failedComponents.size) return { changes: [], code: 1, report: { ...base, items, ...warnings } };
  if (invalidEditedFiles.length) return { changes: [], code: 1, report: { ...base, items: [...items, ...invalidEditedFiles], ...warnings } };
  if (unsupportedPaths.length || failures.items.length || blockingParseErrors) return { changes: [], code: 1,
    report: { ...base, items, ...warnings, ...(blockingParseErrors ? { nextSteps: ['Fix source parse errors before retrying.'] } : {}) } };
  if (!found) return { changes: [], code: 2, report: { ...base, items, refused: { reason: 'no-daytona', message: 'No Daytona dependency or code found.' } } };
  const commands = options.mode === 'upgrade' ? [...new Map(dependency.directories.map(directory => {
    const command = installCommand(directory, options.root); return [command.cwd, command];
  })).values()] : [];
  const nextSteps = [...(safety.note ? [safety.note] : []), ...commands.map(command =>
    `Run ${command.manager} ${command.args.join(' ')} in ${relativePath(process.cwd(), command.cwd) || '.'}`)];
  if (options.mode === 'upgrade') nextSteps.push('Review manual items, then run your type checker and tests. Use --suggest-v2 when ready to move workflows to v2.');
  const report: Report = { ...base, changedFiles: changes.map(change => relativePath(options.root, change.file)).sort(),
    dependencies: options.mode === 'upgrade' ? dependency.dependencies : [], items: items.map(item =>
      selected.items.includes(item) && dependency.changes.length && options.mode === 'upgrade'
        ? { ...item, message: `${item.message} The Daytona dependency is being updated to 2.x; this file needs manual migration.` } : item), nextSteps, ...warnings };
  const manual = items.some(item => item.kind !== 'suggestion' && item.kind !== 'workflow');
  const code = options.strict && manual ? 1 : 0;
  if (!report.dryRun && changes.length) {
    if (!options.yes && process.stdin.isTTY) {
      const prompt = createInterface({ input: process.stdin, output: process.stderr });
      try {
        const answer = await prompt.question(`Change ${changes.length} files? [y/N] `);
        if (!/^y(?:es)?$/i.test(answer.trim())) return { report: { ...report, dryRun: true }, changes, code };
      } finally { prompt.close(); }
    }
    writeChanges(changes, options.root);
  }
  return { report, changes, code };
}
