/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Node, SyntaxKind } from 'ts-morph';
import type { BinaryExpression, CallExpression, ObjectLiteralExpression, SourceFile } from 'ts-morph';
import type { Mapping } from './model.js';
import { unwrap } from './edits.js';
import { isV0Class } from './dockerfile-image.js';
import { isMemberAccess, memberName } from './member-access.js';

type Gpu = NonNullable<Mapping['gpu']>;

/** A create's GPU arguments as v2 takes them, by their 0.x resources names, and the notes on what the rendering changed. */
export type GpuCreate = { readonly arguments: ReadonlyMap<string, string>; readonly notes: readonly string[] };

const GPU = /gpu/i;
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
  return value === undefined || value.getKind() === SyntaxKind.NullKeyword || Node.isIdentifier(value) && value.getText() === 'undefined';
}

/**
 * The value of each plain property of an object literal by name, or
 * undefined when a spread, a computed or quoted key, an accessor or a method
 * could replace one (as in passesDockerfileImage).
 */
function plainProperties(node: ObjectLiteralExpression): ReadonlyMap<string, Node> | undefined {
  const values = new Map<string, Node>();
  for (const property of node.getProperties()) {
    if (Node.isShorthandPropertyAssignment(property)) values.set(property.getName(), property.getNameNode());
    else if (Node.isPropertyAssignment(property) && Node.isIdentifier(property.getNameNode())) values.set(property.getName(), property.getInitializerOrThrow());
    else return undefined;
  }
  return values.size === node.getProperties().length ? values : undefined;
}

class GpuTypes {
  readonly unnamed = new Map<string, string>();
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
      const wire = literal.toLowerCase();
      if (!Object.values(this.gpu.v2Types).includes(wire)) {
        const name = Object.entries(this.gpu.v0Types).find(([, v0]) => v0.toLowerCase() === wire)?.[0] ?? literal;
        if (!this.unnamed.has(name)) this.unnamed.set(name, wire);
      }
      return quoted(wire);
    }
    this.asWritten = true;
    return value.getText();
  }
}

/**
 * The GPU arguments of a create whose parameters object is an inline object
 * literal with an inline resources object literal that asks for GPUs (a
 * count other than 0, or a type with no count; an explicit count of 0 asks
 * for none, as in 0.x), as the Python tool's gpu_create proves.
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
  const count = fields.get(gpu.ts.count);
  const kind = fields.get(gpu.ts.type);
  const zero = (node: Node): boolean => {
    const value = unwrap(node);
    return Node.isNumericLiteral(value) && value.getLiteralValue() === 0;
  };
  const asks = count !== undefined && !isAbsent(count) ? !zero(count) : kind !== undefined && !isAbsent(kind);
  if (!asks) return undefined;
  const rendered = new Map<string, string>();
  const notes: string[] = [];
  if (count !== undefined && !isAbsent(count)) rendered.set(gpu.ts.count, count.getText());
  if (kind !== undefined && !isAbsent(kind)) {
    const types = new GpuTypes(gpu, mapping);
    rendered.set(gpu.ts.type, types.expression(kind));
    for (const [name, value] of types.unnamed) notes.push(gpu.ts.unnamed.replaceAll('{name}', name).replaceAll('{value}', quoted(value)));
    if (types.asWritten) notes.push(gpu.ts.asWritten);
  }
  return { arguments: rendered, notes };
}

/** Each equality comparison of an uppercase 0.x GPU type name with an operand that names a GPU, and the message for it. */
export function gpuTypeComparisons(source: SourceFile, mapping: Mapping): readonly (readonly [BinaryExpression, string])[] {
  const gpu = mapping.gpu;
  if (gpu === undefined) return [];
  const names = new Set(Object.values(gpu.v0Types));
  const found: (readonly [BinaryExpression, string])[] = [];
  for (const node of source.getDescendantsOfKind(SyntaxKind.BinaryExpression)) {
    if (!EQUALITY.has(node.getOperatorToken().getKind())) continue;
    for (const [literal, other] of [[node.getLeft(), node.getRight()], [node.getRight(), node.getLeft()]] as const) {
      const value = stringValue(literal);
      if (value === undefined || !names.has(value) || !GPU.test(other.getText())) continue;
      found.push([node, gpu.ts.comparison.replaceAll('{literal}', quoted(value)).replaceAll('{lower}', quoted(value.toLowerCase()))]);
    }
  }
  return found;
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
    found.push([node, (v2 === undefined ? gpu.ts.unnamedRead : gpu.ts.memberRead).replaceAll('{name}', name)
      .replaceAll('{v0}', quoted(v0)).replaceAll('{value}', quoted(v2 ?? v0.toLowerCase()))]);
  }
  return found;
}
