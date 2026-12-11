/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Node, SyntaxKind } from 'ts-morph';
import type { CallExpression, ObjectLiteralExpression, SourceFile } from 'ts-morph';
import type { Mapping } from './model.js';
import { unwrap } from './edits.js';
import { isV0Class } from './dockerfile-image.js';
import { isMemberAccess, memberName } from './member-access.js';
import { declarations } from './bindings.js';

type Gpu = NonNullable<Mapping['gpu']>;

/** A create's GPU arguments as v2 takes them, by their 0.x resources names, and the notes on what the rendering changed. */
export type GpuCreate = { readonly arguments: ReadonlyMap<string, string>; readonly notes: readonly string[] };

const EQUALITY = new Set([SyntaxKind.EqualsEqualsEqualsToken, SyntaxKind.ExclamationEqualsEqualsToken,
  SyntaxKind.EqualsEqualsToken, SyntaxKind.ExclamationEqualsToken]);

/** A single-quoted TypeScript string literal of `value`, with every character a literal needs escaped. */
function quoted(value: string): string {
  return `'${JSON.stringify(value).slice(1, -1).replaceAll('\\"', '"').replaceAll("'", "\\'")}'`;
}

function stringValue(node: Node): string | undefined {
  const value = unwrap(node);
  return Node.isStringLiteral(value) || Node.isNoSubstitutionTemplateLiteral(value) ? value.getLiteralValue() : undefined;
}

function isAbsent(node: Node | undefined): boolean {
  const value = node === undefined ? undefined : unwrap(node);
  // A local binding named `undefined` is not the global value.
  return value === undefined || value.getKind() === SyntaxKind.NullKeyword ||
    Node.isIdentifier(value) && value.getText() === 'undefined' && declarations(value).length === 0;
}

/**
 * The value of each plain property of an object literal by name (an
 * identifier or a quoted key; a later one replaces an earlier one, as at run
 * time), or undefined when a spread, a computed key, an accessor or a method
 * could replace one.
 */
function plainProperties(node: ObjectLiteralExpression): ReadonlyMap<string, Node> | undefined {
  const values = new Map<string, Node>();
  for (const property of node.getProperties()) {
    if (Node.isShorthandPropertyAssignment(property)) values.set(property.getName(), property.getNameNode());
    else if (Node.isPropertyAssignment(property)) {
      const name = property.getNameNode();
      if (Node.isIdentifier(name)) values.set(name.getText(), property.getInitializerOrThrow());
      else if (Node.isStringLiteral(name) || Node.isNoSubstitutionTemplateLiteral(name)) values.set(name.getLiteralValue(), property.getInitializerOrThrow());
      else return undefined;
    } else return undefined;
  }
  return values;
}

/** The value of a numeric literal, signed or not: `0`, `0.0`, `-0` and `+0` are all 0. */
function numberValue(node: Node): number | undefined {
  const value = unwrap(node);
  if (Node.isNumericLiteral(value)) return value.getLiteralValue();
  if (Node.isPrefixUnaryExpression(value) && (value.getOperatorToken() === SyntaxKind.MinusToken || value.getOperatorToken() === SyntaxKind.PlusToken)) {
    const operand = numberValue(value.getOperand());
    return operand === undefined ? undefined : value.getOperatorToken() === SyntaxKind.MinusToken ? -operand : operand;
  }
  return undefined;
}

/**
 * `template` with each placeholder replaced by its value as written, in one
 * pass: no `$` patterns, and a value that holds another placeholder stays.
 */
function fill(template: string, values: Readonly<Record<string, string>>): string {
  return template.replace(/\{(\w+)\}/g, (placeholder, name: string) => Object.hasOwn(values, name) ? values[name] ?? placeholder : placeholder);
}

class GpuTypes {
  readonly unnamed = new Map<string, string>();
  readonly invalid: string[] = [];
  asWritten = false;
  constructor(private readonly gpu: Gpu, private readonly mapping: Mapping) {}

  expression(node: Node): string {
    const value = unwrap(node);
    if (Node.isArrayLiteralExpression(value) && !value.getElements().some(Node.isSpreadElement)) {
      return `[${value.getElements().map((element) => this.one(element)).join(', ')}]`;
    }
    return this.one(value);
  }

  private one(node: Node): string {
    const value = unwrap(node);
    const member = isMemberAccess(value) && isV0Class(value.getExpression(), this.gpu.ts.gpuType, this.mapping) ? memberName(value) : undefined;
    if (member !== undefined && Object.hasOwn(this.gpu.v0Types, member)) {
      const v2 = this.gpu.v2Types[member];
      if (v2 !== undefined) return quoted(v2);
      const wire = (this.gpu.v0Types[member] ?? member).toLowerCase();
      if (!this.unnamed.has(member)) this.unnamed.set(member, wire);
      return quoted(wire);
    }
    const literal = stringValue(value);
    if (literal !== undefined) {
      // A name either major knows is written as v2 spells it (lowercase); any
      // other name is sent unchanged by createGpu, as by 0.x, so it is kept as written.
      const lower = literal.toLowerCase();
      if (Object.values(this.gpu.v2Types).includes(lower)) return quoted(lower);
      const member = Object.entries(this.gpu.v0Types).find(([, v0]) => v0.toLowerCase() === lower)?.[0];
      const wire = member === undefined ? literal : lower;
      if (!this.unnamed.has(member ?? literal)) this.unnamed.set(member ?? literal, wire);
      return quoted(wire);
    }
    const text = value.getText();
    // A literal that is not a string (a number, a boolean, null, undefined) is no type name: v2 refuses it before sending.
    if (numberValue(value) !== undefined || value.getKind() === SyntaxKind.TrueKeyword || value.getKind() === SyntaxKind.FalseKeyword ||
      isAbsent(value)) {
      if (!this.invalid.includes(text)) this.invalid.push(text);
      return text;
    }
    this.asWritten = true;
    return text;
  }
}

/**
 * The GPU arguments of a create whose parameters object is an inline object
 * literal with an inline resources object literal that sets a GPU count or
 * type, as the Python tool's gpu_create proves. A numeric literal count of 0
 * (`0`, `0.0`, `-0`) asks for none, as in 0.x, and keeps the ordinary form;
 * a count that is not a numeric literal may be 0 at run time, so it is
 * passed as written with a note.
 */
export function gpuCreate(call: CallExpression, mapping: Mapping): GpuCreate | undefined {
  const gpu = mapping.gpu;
  const [first] = call.getArguments();
  if (gpu === undefined || first === undefined) return undefined;
  const parameters = unwrap(first);
  if (!Node.isObjectLiteralExpression(parameters)) return undefined;
  const resources = plainProperties(parameters)?.get(gpu.ts.parameter);
  const literal = resources === undefined ? undefined : unwrap(resources);
  if (literal === undefined || !Node.isObjectLiteralExpression(literal)) return undefined;
  const fields = plainProperties(literal);
  if (fields === undefined) return undefined;
  const given = (node: Node | undefined): Node | undefined => node === undefined || isAbsent(node) ? undefined : node;
  const count = given(fields.get(gpu.ts.count));
  const kind = given(fields.get(gpu.ts.type));
  // A numeric literal count decides (0 asks for none, as in 0.x); any other
  // count may be 0 at run time, so the GPU form gets a note saying so.
  const number = count === undefined ? undefined : numberValue(count);
  if (count === undefined && kind === undefined || number === 0) return undefined;
  const rendered = new Map<string, string>();
  const notes: string[] = [];
  // An integral literal is written as the integer v2 takes (1.0 and 1e0 are 1), as the Python tool writes it.
  if (count !== undefined) rendered.set(gpu.ts.count, number !== undefined && Number.isSafeInteger(number) ? String(number) : count.getText());
  if (kind !== undefined) {
    const types = new GpuTypes(gpu, mapping);
    rendered.set(gpu.ts.type, types.expression(kind));
    for (const [name, value] of types.unnamed) notes.push(fill(gpu.ts.unnamed, { name, value: quoted(value) }));
    if (types.asWritten) notes.push(gpu.ts.asWritten);
    for (const value of types.invalid) notes.push(fill(gpu.ts.typeInvalid, { value }));
  }
  // A literal other than a number (true, '2') is no count v2 takes, as is a numeric literal v2 refuses
  // (not a whole number a double holds, or below 1); any other expression may be 0 at run time.
  const literalCount = count !== undefined && number === undefined && (stringValue(count) !== undefined ||
    [SyntaxKind.TrueKeyword, SyntaxKind.FalseKeyword].includes(unwrap(count).getKind()));
  const refused = number !== undefined && !(Number.isSafeInteger(number) && number >= 1);
  if (count !== undefined && (literalCount || refused)) notes.push(fill(gpu.ts.countInvalid, { count: count.getText() }));
  else if (count !== undefined && number === undefined) notes.push(gpu.ts.countAsWritten);
  return { arguments: rendered, notes };
}

/**
 * Whether the file uses an SDK module: an import or export declaration,
 * `import sdk = require(...)`, the global `require(...)` or `import(...)`, as
 * the Python tool's import proof and its `importlib.import_module` /
 * `__import__` loads.
 */
function importsSdk(source: SourceFile, mapping: Mapping): boolean {
  const sdk = (module: string | undefined): boolean =>
    module !== undefined && mapping.v0Modules.ts.old.some((name) => module === name || module.startsWith(`${name}/`));
  if (source.getImportDeclarations().some((declaration) => sdk(declaration.getModuleSpecifierValue()))) return true;
  if (source.getExportDeclarations().some((declaration) => sdk(declaration.getModuleSpecifierValue()))) return true;
  // `import sdk = require('@daytonaio/sdk')`
  if (source.getDescendantsOfKind(SyntaxKind.ImportEqualsDeclaration).some((declaration) => {
    const reference = declaration.getModuleReference();
    if (!Node.isExternalModuleReference(reference)) return false;
    const expression = reference.getExpression();
    return expression !== undefined && sdk(stringValue(expression));
  })) return true;
  return source.getDescendantsOfKind(SyntaxKind.CallExpression).some((call) => {
    const [argument] = call.getArguments();
    if (argument === undefined || !sdk(stringValue(argument))) return false;
    const callee = call.getExpression();
    // `import('@daytonaio/sdk')`, or the global require only: a local function of that name loads nothing.
    return callee.getKind() === SyntaxKind.ImportKeyword || Node.isIdentifier(callee) && callee.getText() === 'require' &&
      declarations(callee).every((declaration) => declaration.getSourceFile().isDeclarationFile());
  });
}

/**
 * Each equality comparison, in a file that uses the SDK, of an uppercase 0.x
 * GPU type name with a read of a `gpuType` field (by name or a literal key),
 * and each `case` of that name in a `switch` on such a read, with the
 * message for it.
 */
export function gpuTypeComparisons(source: SourceFile, mapping: Mapping): readonly (readonly [Node, string])[] {
  const gpu = mapping.gpu;
  if (gpu === undefined || !importsSdk(source, mapping)) return [];
  const names = new Set(Object.values(gpu.v0Types));
  const readsTypeField = (node: Node): boolean => {
    const value = unwrap(node);
    return isMemberAccess(value) && memberName(value) === gpu.ts.type;
  };
  const message = (value: string): string => fill(gpu.ts.comparison, { literal: quoted(value), lower: quoted(value.toLowerCase()) });
  const found: (readonly [Node, string])[] = [];
  for (const node of source.getDescendantsOfKind(SyntaxKind.BinaryExpression)) {
    if (!EQUALITY.has(node.getOperatorToken().getKind())) continue;
    for (const [literal, other] of [[node.getLeft(), node.getRight()], [node.getRight(), node.getLeft()]] as const) {
      const value = stringValue(literal);
      if (value === undefined || !names.has(value) || !readsTypeField(other)) continue;
      found.push([node, message(value)]);
    }
  }
  for (const node of source.getDescendantsOfKind(SyntaxKind.SwitchStatement)) {
    if (!readsTypeField(node.getExpression())) continue;
    for (const clause of node.getClauses()) {
      if (!Node.isCaseClause(clause)) continue;
      const value = stringValue(clause.getExpression());
      if (value !== undefined && names.has(value)) found.push([clause.getExpression(), message(value)]);
    }
  }
  return found.sort(([left], [right]) => left.getStart() - right.getStart());
}

/**
 * Each read of a 0.x `GpuType` member that is not part of a create the tool
 * converted (`converted`), and the message for it: v2 `GpuType` is a type,
 * and its names are lowercase.
 */
export function gpuTypeReads(source: SourceFile, mapping: Mapping, converted: (node: Node) => boolean): readonly (readonly [Node, string])[] {
  const gpu = mapping.gpu;
  if (gpu === undefined) return [];
  const found: (readonly [Node, string])[] = [];
  for (const node of source.getDescendants()) {
    if (!isMemberAccess(node)) continue;
    const name = memberName(node);
    if (name === undefined || !Object.hasOwn(gpu.v0Types, name) || !isV0Class(node.getExpression(), gpu.ts.gpuType, mapping) || converted(node)) continue;
    const v0 = gpu.v0Types[name] ?? name;
    const v2 = gpu.v2Types[name];
    found.push([node, fill(v2 === undefined ? gpu.ts.unnamedRead : gpu.ts.memberRead, { name, v0: quoted(v0), value: quoted(v2 ?? v0.toLowerCase()) })]);
  }
  return found;
}
