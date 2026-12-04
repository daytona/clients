/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createRequire } from 'node:module';
import { join } from 'node:path';

// Installed by the mapping CI job; never use emitted declarations from dist.
const require = createRequire(new URL('../../sdk-typescript/package.json', import.meta.url));
const ts = require('typescript');

function walk(node, visit) {
  visit(node);
  ts.forEachChild(node, (child) => walk(child, visit));
}

function rootIdentifier(node) {
  if (ts.isIdentifier(node)) return node.text;
  if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)
    || ts.isCallExpression(node) || ts.isAwaitExpression(node) || ts.isParenthesizedExpression(node)) {
    return rootIdentifier(node.expression);
  }
}

function receiverType(name, entry, receivers) {
  if (name === 'client') return 'RootDaytona';
  if (name === 'sandbox') return 'V2.Sandbox';
  // These v0 receiver names became handles in v2, not same-named services.
  if (entry.receiver === 'ptyHandle') {
    return name === 'connection' ? 'Awaited<ReturnType<V2.ProcessHandle["attach"]>>' : 'V2.ProcessHandle';
  }
  const type = receivers[entry.receiver]?.ts?.types[0];
  return type ? `V2.${type}` : 'unknown';
}

function formSource(entry, receivers) {
  const form = entry.v2.ts.replace(/\{(client|sandbox)\}/g, '$1');
  const source = ts.createSourceFile('form.ts', form, ts.ScriptTarget.Latest, true);
  const references = new Set();
  const locals = new Set();
  const memberRoots = new Set();
  walk(source, (node) => {
    if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) {
      memberRoots.add(rootIdentifier(node));
    }
    if (!ts.isIdentifier(node)) return;
    const parent = node.parent;
    if ((ts.isVariableDeclaration(parent) || ts.isParameter(parent)) && parent.name === node) {
      locals.add(node.text);
      return;
    }
    if ((ts.isPropertyAccessExpression(parent) && parent.name === node)
      || (ts.isPropertyAssignment(parent) && parent.name === node)) return;
    references.add(node.text);
  });
  const parameters = [...references].filter((name) => !locals.has(name) && name !== 'undefined').map((name) => {
    const isReceiver = memberRoots.has(name) || name === 'client' || name === 'sandbox';
    // Only opaque user DATA arguments get any. SDK receivers must stay typed.
    return `${name}: ${isReceiver ? receiverType(name, entry, receivers) : 'any'}`;
  });
  return `import type { Daytona as RootDaytona } from './index.js';
import type * as V2 from './v2/index.js';
async function check(${parameters.join(', ')}) {\n${form}\n}\n`;
}

function compile(sources, sdkRoot) {
  const directory = join(sdkRoot, 'sdk-typescript');
  const config = ts.readConfigFile(join(directory, 'tsconfig.json'), ts.sys.readFile);
  if (config.error) throw new SyntaxError(ts.flattenDiagnosticMessageText(config.error.messageText, '\n'));
  const parsed = ts.parseJsonConfigFileContent(config.config, ts.sys, directory);
  const options = { ...parsed.options, noEmit: true, noUnusedLocals: false, noUnusedParameters: false };
  const forms = new Map();
  for (const entry of sources) {
    const path = join(directory, 'src', `__v2_surface_${forms.size}.ts`);
    forms.set(path, { entry, source: ts.createSourceFile(path, entry.text, options.target, true) });
  }
  if (!forms.size) return [];
  const host = ts.createCompilerHost(options);
  const readSource = host.getSourceFile.bind(host);
  const fileExists = host.fileExists.bind(host);
  host.getSourceFile = (...args) => forms.get(args[0])?.source ?? readSource(...args);
  host.fileExists = (path) => forms.has(path) || fileExists(path);
  // One program amortizes parsing the SDK and dependencies across all forms.
  const program = ts.createProgram([...forms.keys()], options, host);
  const problems = [];
  for (const diagnostic of [...program.getOptionsDiagnostics(), ...program.getGlobalDiagnostics()]) {
    problems.push(`ts compiler ${ts.flattenDiagnosticMessageText(diagnostic.messageText, ' ')}`);
  }
  for (const { entry, source } of forms.values()) {
    for (const diagnostic of [...program.getSyntacticDiagnostics(source), ...program.getSemanticDiagnostics(source)]) {
      problems.push(`${entry.id} ts TS${diagnostic.code}: ${ts.flattenDiagnosticMessageText(diagnostic.messageText, ' ')} | ${entry.form}`);
    }
  }
  return problems;
}

export function checkTsForms(mapping, sdkRoot) {
  const sources = mapping.suggestions.filter((entry) => entry.v2.ts !== null)
    .map((entry) => ({ id: entry.id, form: entry.v2.ts, text: formSource(entry, mapping.receivers ?? {}) }));
  return { count: sources.length, problems: compile(sources, sdkRoot) };
}

/**
 * `{ receiver, method, args }` of source when it is exactly one call
 * `name.method(a, b, ...)` with plain identifier arguments, else undefined.
 */
export function rewriteCall(source) {
  const file = ts.createSourceFile('rewrite.ts', source, ts.ScriptTarget.Latest, true);
  if (file.statements.length !== 1 || !ts.isExpressionStatement(file.statements[0])) return undefined;
  const call = file.statements[0].expression;
  if (!ts.isCallExpression(call) || call.typeArguments || call.questionDotToken) return undefined;
  const callee = call.expression;
  if (!ts.isPropertyAccessExpression(callee) || callee.questionDotToken || !ts.isIdentifier(callee.expression) ||
    !ts.isIdentifier(callee.name) || !call.arguments.every(ts.isIdentifier)) return undefined;
  return { receiver: callee.expression.text, method: callee.name.text, args: call.arguments.map((argument) => argument.text) };
}

/** A rewrite template with its receiver and positional arguments as identifiers. */
export function renderedRewrite(template) {
  return template.replaceAll('{receiver}', 'receiver').replace(/\{(\d+)\}/g, 'arg$1');
}

/**
 * Every v2Receivers type is a class `@daytona/sdk/v2` exports, and every
 * direct row's rewrite type-checks on each of its receiver's types, which
 * have no member of the row's 0.x name (the 0.x call would then already be v2).
 */
export function checkTsRewrites(mapping, sdkRoot) {
  const sources = [];
  const problems = [];
  const header = "import type * as V2 from './v2/index.js';\n";
  for (const [key, receiver] of Object.entries(mapping.v2Receivers ?? {})) {
    // Every entry names its classes, whether or not a direct row uses it yet.
    if (receiver.ts.types.length === 0) problems.push(`v2Receivers.${key} ts: no class`);
    for (const type of receiver.ts.types) {
      sources.push({ id: `v2Receivers.${key}`, form: type,
        text: `${header}export type Instance = InstanceType<typeof V2.${type}>;\n` });
    }
  }
  for (const entry of mapping.suggestions) {
    if (entry.rewrite === undefined) continue;
    if (entry.category !== 'direct') {
      problems.push(`${entry.id} (rewrite) ts: only a direct row has a rewrite`);
      continue;
    }
    const types = mapping.v2Receivers?.[entry.rewrite.receiver]?.ts.types ?? [];
    const slots = [...entry.rewrite.ts.matchAll(/\{(receiver|\d+)\}/g)].map((match) => match[1]);
    const arity = slots.length - 1;
    if (slots.join() !== ['receiver', ...Array.from({ length: arity }, (_, index) => String(index))].join() ||
      !entry.rewrite.ts.startsWith('{receiver}.') || /\{(?:receiver|\d)/.test(entry.rewrite.ts.replace(/\{(receiver|\d+)\}/g, ''))) {
      problems.push(`${entry.id} (rewrite) ts: expected {receiver} then {0}, {1}, ... each once, in order | ${entry.rewrite.ts}`);
      continue;
    }
    // A rewrite is exactly `{receiver}.method({0}, {1}, ...)`: every argument
    // carried through as written, nothing added or transformed, and the
    // method the row's v2 form calls with as many arguments.
    const shape = rewriteCall(renderedRewrite(entry.rewrite.ts));
    if (shape === undefined || shape.receiver !== 'receiver' ||
      shape.args.join() !== Array.from({ length: arity }, (_, index) => `arg${index}`).join()) {
      problems.push(`${entry.id} (rewrite) ts: expected {receiver}.method({0}, {1}, ...) with each argument passed through | ${entry.rewrite.ts}`);
      continue;
    }
    const expected = typeof entry.v2.ts === 'string' ? rewriteCall(entry.v2.ts) : undefined;
    if (expected === undefined || expected.method !== shape.method || expected.args.length !== arity) {
      problems.push(`${entry.id} (rewrite) ts: is not the v2 form's call ${entry.v2.ts} with the same arguments | ${entry.rewrite.ts}`);
      continue;
    }
    if (types.length === 0) {
      problems.push(`${entry.id} (rewrite) ts: v2Receivers.${entry.rewrite.receiver} names no TypeScript class | ${entry.rewrite.ts}`);
      continue;
    }
    const form = renderedRewrite(entry.rewrite.ts);
    const parameters = Array.from({ length: arity }, (_, index) => `, arg${index}: any`).join('');
    for (const type of types) {
      sources.push({ id: `${entry.id} (rewrite)`, form: entry.rewrite.ts,
        text: `${header}export async function check(receiver: V2.${type}${parameters}) {\n  await ${form};\n` +
          (entry.v0.ts === null ? '' : `  // @ts-expect-error the v2 class has no ${entry.v0.ts}\n  void receiver.${entry.v0.ts};\n`) + '}\n' });
    }
  }
  return { count: sources.length, problems: [...problems, ...compile(sources, sdkRoot)] };
}
