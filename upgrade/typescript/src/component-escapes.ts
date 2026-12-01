/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Node, SyntaxKind } from 'ts-morph';
import type { Identifier, SourceFile, ts } from 'ts-morph';
import { daytonaModule } from './bindings.js';
import type { ComponentSource } from './components.js';
import { outsideScripts } from './components.js';
import type { Mapping } from './model.js';
import type { Receivers } from './receivers.js';

// Markup is never rewritten, so a component is migrated only when this can be
// proved from its scripts alone: every Daytona binding stays inside the
// script blocks, used only in member, call and construction positions.
//
// Daytona bindings are a script's Daytona imports, bindings the receiver
// analysis proves or finds plausible as Daytona clients, and, transitively,
// bindings declared with a Daytona binding in their type (annotation, type
// argument or assertion) or initialized with a construction or call of one
// (`new Daytona()`). A plausible client read through a member of a Daytona
// binding or a proven client (`await daytona.create()`, `daytona.volume`) is
// exempt: the migration routes that read through `.v0`, so it yields the same
// 0.x value before and after. A read through any other object
// (`useNuxtApp().$daytona`, `Astro.locals.daytona`) is not rewritten while the
// client behind it may be, so it stays a Daytona binding.

export type Escape = { readonly name: string; readonly offset: number; readonly reason: string };

type Classified = { readonly track?: readonly Node[] } | { readonly escape: string };

const declarationKinds = new Set([SyntaxKind.VariableDeclaration, SyntaxKind.BindingElement, SyntaxKind.Parameter,
  SyntaxKind.FunctionDeclaration, SyntaxKind.ClassDeclaration, SyntaxKind.InterfaceDeclaration, SyntaxKind.TypeAliasDeclaration,
  SyntaxKind.EnumDeclaration, SyntaxKind.TypeParameter]);

function isDeclarationName(id: Identifier): boolean {
  const parent = id.getParent();
  if (Node.isImportSpecifier(parent)) return (parent.getAliasNode() ?? parent.getNameNode()) === id;
  if (Node.isImportClause(parent) || Node.isNamespaceImport(parent)) return true;
  return declarationKinds.has(parent.getKind()) && (parent as Node & { getNameNode(): Node | undefined }).getNameNode() === id;
}

/** The identifiers a declaration binds (every name of a destructuring pattern). */
function boundNames(declaration: Node): readonly Node[] {
  const name = (declaration as Node & { getNameNode?: () => Node | undefined }).getNameNode?.();
  if (!name) return [];
  return Node.isIdentifier(name) ? [name] : name.getDescendantsOfKind(SyntaxKind.Identifier).filter(id => {
    const parent = id.getParent();
    return Node.isBindingElement(parent) && parent.getNameNode() === id;
  });
}

/** The declaration a Daytona type reference makes Daytona, or undefined when it cannot be classified. */
function typeOwner(start: Node): readonly Node[] | undefined {
  let child = start;
  for (let node = start.getParent(); node; child = node, node = node.getParent()) {
    if (Node.isVariableDeclaration(node) || Node.isBindingElement(node) || Node.isParameterDeclaration(node)) return boundNames(node);
    if (Node.isInterfaceDeclaration(node) || Node.isTypeAliasDeclaration(node) || Node.isTypeParameterDeclaration(node)) return [node.getNameNode()];
    // A class member holding a client is reached through `this`: not followed.
    if (Node.isPropertyDeclaration(node) || Node.isMethodDeclaration(node) || Node.isGetAccessorDeclaration(node) ||
      Node.isSetAccessorDeclaration(node) || Node.isClassDeclaration(node) || Node.isClassExpression(node)) return undefined;
    if (Node.isFunctionDeclaration(node)) return node.getReturnTypeNode() === child ? boundNames(node) : undefined;
    if (Node.isArrowFunction(node) || Node.isFunctionExpression(node)) {
      if (node.getReturnTypeNode() !== child) return undefined;
      continue;
    }
    if (Node.isStatement(node) || Node.isSourceFile(node)) return undefined;
  }
  return undefined;
}

function sinkReason(sink: Node, value: Node): string {
  if (Node.isShorthandPropertyAssignment(sink) || Node.isPropertyAssignment(sink)) return 'is stored in an object';
  if (Node.isCallExpression(sink) || Node.isNewExpression(sink)) return 'is passed as an argument';
  if (Node.isReturnStatement(sink) || Node.isArrowFunction(sink)) return 'is returned';
  if (Node.isBinaryExpression(sink) && sink.getOperatorToken().getKind() === SyntaxKind.EqualsToken) {
    return sink.getLeft() === value ? 'is reassigned' : 'is assigned';
  }
  if (Node.isExportAssignment(sink) || Node.isExportSpecifier(sink)) return 'is exported';
  if (Node.isSpreadElement(sink) || Node.isSpreadAssignment(sink)) return 'is spread';
  if (Node.isArrayLiteralExpression(sink)) return 'is stored in an array';
  if (Node.isHeritageClause(sink) || Node.isExpressionWithTypeArguments(sink)) return 'is extended';
  return 'is used as a value';
}

/** Where one reference to a Daytona binding sits. */
function classify(id: Identifier): Classified {
  const parent = id.getParent();
  if (Node.isShorthandPropertyAssignment(parent)) return { escape: 'is stored in an object' };
  if (Node.isExportSpecifier(parent)) return { escape: 'is exported' };
  // Type positions.
  let type: Node = id;
  while (Node.isQualifiedName(type.getParent()) && (type.getParent() as Node & { getLeft(): Node }).getLeft() === type) type = type.getParentOrThrow();
  const typeParent = type.getParent();
  if (Node.isTypeReference(typeParent) || Node.isTypeQuery(typeParent)) {
    const owner = typeOwner(typeParent);
    return owner ? { track: owner } : { escape: 'is used in a type the tool cannot follow' };
  }
  if (Node.isExpressionWithTypeArguments(typeParent)) {
    const clause = typeParent.getParent();
    const extendsClass = Node.isHeritageClause(clause) && clause.getToken() === SyntaxKind.ExtendsKeyword &&
      (Node.isClassDeclaration(clause.getParent()) || Node.isClassExpression(clause.getParent()));
    if (extendsClass) return { escape: 'is extended' };
    const owner = typeOwner(typeParent);
    return owner ? { track: owner } : { escape: 'is used in a type the tool cannot follow' };
  }
  if (Node.isBinaryExpression(parent) && parent.getOperatorToken().getKind() === SyntaxKind.InstanceOfKeyword && parent.getRight() === id) return {};
  if (Node.isTypeOfExpression(parent)) return {};
  // Value positions: follow member, call and construction chains.
  let value: Node = id;
  let accessed = false;
  let constructed = false;
  for (;;) {
    const next = value.getParent();
    if ((Node.isPropertyAccessExpression(next) || Node.isElementAccessExpression(next)) && next.getExpression() === value) {
      if (!accessed) {
        const member = Node.isPropertyAccessExpression(next) ? next.getName() : next.getArgumentExpression()?.asKind(SyntaxKind.StringLiteral)?.getLiteralValue();
        if (member === undefined || member === 'constructor' || member === 'prototype' || member === '__proto__') {
          return { escape: 'is read through a member the tool cannot follow' };
        }
      }
      accessed = true;
    } else if ((Node.isCallExpression(next) || Node.isNewExpression(next)) && next.getExpression() === value) {
      if (!accessed) constructed = true;
    } else if (!((Node.isParenthesizedExpression(next) || Node.isNonNullExpression(next) || Node.isAwaitExpression(next) ||
      Node.isAsExpression(next) || Node.isSatisfiesExpression(next) || Node.isTypeAssertion(next)) && next.getExpression() === value)) break;
    value = next;
  }
  if (accessed) return {};
  const sink = value.getParentOrThrow();
  if (Node.isExpressionStatement(sink) || Node.isVoidExpression(sink)) return {};
  if ((Node.isVariableDeclaration(sink) || Node.isBindingElement(sink) || Node.isParameterDeclaration(sink)) && sink.getInitializer() === value) {
    if (!constructed) return { escape: 'is aliased' };
    return Node.isIdentifier(sink.getNameNode()) ? { track: boundNames(sink) } : { escape: 'is destructured' };
  }
  return { escape: sinkReason(sink, value) };
}

function unwrapValue(start: Node | undefined): Node | undefined {
  let node = start;
  while (Node.isAwaitExpression(node) || Node.isParenthesizedExpression(node) || Node.isNonNullExpression(node) ||
    Node.isAsExpression(node) || Node.isSatisfiesExpression(node) || Node.isTypeAssertion(node)) node = node.getExpression();
  return node;
}

/** The object an initializer reads a member of (`a` in `a.b`, `a['b']`, `a.b(...)`, awaited or wrapped), if it is such a read. */
function memberReadObject(initializer: Node | undefined): Node | undefined {
  let node = unwrapValue(initializer);
  if (Node.isCallExpression(node)) node = node.getExpression();
  return Node.isPropertyAccessExpression(node) || Node.isElementAccessExpression(node) ? unwrapValue(node.getExpression()) : undefined;
}

function isExported(name: Node): boolean {
  const declaration = name.getParent();
  if (Node.isFunctionDeclaration(declaration) || Node.isClassDeclaration(declaration)) return declaration.isExported() || declaration.isDefaultExport();
  const statement = declaration?.getFirstAncestorByKind(SyntaxKind.VariableStatement);
  return statement !== undefined && statement.isExported();
}

function symbolOf(id: Identifier): ts.Symbol | undefined {
  return id.getSymbol()?.compilerSymbol;
}

/** The first way a Daytona binding of one script source leaves the script, and that source's Daytona names. */
function sourceEscape(source: SourceFile, receivers: Receivers, mapping: Mapping): { readonly escape?: Escape; readonly names: readonly string[] } {
  const tracked = new Map<ts.Symbol, Node>();
  const valueImports: Node[] = [];
  const escapes: Escape[] = [];
  const track = (node: Node): boolean => {
    const symbol = Node.isIdentifier(node) ? symbolOf(node) : undefined;
    if (!symbol || tracked.has(symbol)) return false;
    tracked.set(symbol, node);
    return true;
  };
  for (const literal of [...source.getDescendantsOfKind(SyntaxKind.StringLiteral), ...source.getDescendantsOfKind(SyntaxKind.NoSubstitutionTemplateLiteral)]) {
    if (!daytonaModule(literal.getLiteralValue(), mapping)) continue;
    const declaration = literal.getParent();
    if (!Node.isImportDeclaration(declaration)) {
      escapes.push({ name: literal.getLiteralValue(), offset: literal.getStart(), reason: 'is loaded or re-exported outside an import declaration' });
      continue;
    }
    const clause = declaration.getImportClause();
    const names = [clause?.getDefaultImport(), clause?.getNamespaceImport(),
      ...declaration.getNamedImports().map(specifier => specifier.getAliasNode() ?? specifier.getNameNode())].filter((node): node is Identifier => node !== undefined);
    for (const name of names) {
      track(name);
      const specifier = name.getParent();
      if (!declaration.isTypeOnly() && !(Node.isImportSpecifier(specifier) && specifier.isTypeOnly())) valueImports.push(name);
    }
  }
  for (const declaration of source.getImportDeclarations()) {
    const clause = declaration.getImportClause();
    for (const name of [clause?.getDefaultImport(), clause?.getNamespaceImport(),
      ...declaration.getNamedImports().map(specifier => specifier.getAliasNode() ?? specifier.getNameNode())]) {
      if (name && (receivers.client(name) || receivers.plausible(name))) track(name);
    }
  }
  // Clients from elsewhere: a proven client, or a plausible one unless it is
  // read through a member of a Daytona binding or a proven client (a 0.x
  // result such as a sandbox list). Imports first, so a read off an imported
  // client is exempt.
  for (const declaration of [...source.getDescendantsOfKind(SyntaxKind.VariableDeclaration), ...source.getDescendantsOfKind(SyntaxKind.BindingElement),
    ...source.getDescendantsOfKind(SyntaxKind.Parameter)]) {
    const object = memberReadObject(declaration.getInitializer());
    const symbol = Node.isIdentifier(object) ? symbolOf(object) : undefined;
    const exempt = object !== undefined && (symbol !== undefined && tracked.has(symbol) || receivers.client(object));
    for (const name of boundNames(declaration)) if (receivers.client(name) || !exempt && receivers.plausible(name)) track(name);
  }
  const identifiers = source.getDescendantsOfKind(SyntaxKind.Identifier);
  const used = new Set<ts.Symbol>();
  const checked = new Set<Identifier>();
  for (let changed = true; changed;) {
    changed = false;
    for (const id of identifiers) {
      if (checked.has(id) || isDeclarationName(id)) continue;
      const parent = id.getParent();
      const symbol = Node.isShorthandPropertyAssignment(parent)
        ? source.getProject().getTypeChecker().compilerObject.getShorthandAssignmentValueSymbol(parent.compilerNode)
        : Node.isExportSpecifier(parent)
          ? source.getProject().getTypeChecker().compilerObject.getExportSpecifierLocalTargetSymbol(parent.compilerNode)
          : symbolOf(id);
      if (!symbol || !tracked.has(symbol)) continue;
      checked.add(id);
      used.add(symbol);
      const result = classify(id);
      if ('escape' in result) escapes.push({ name: id.getText(), offset: id.getStart(), reason: result.escape });
      else for (const node of result.track ?? []) changed = track(node) || changed;
    }
  }
  for (const node of tracked.values()) if (isExported(node)) escapes.push({ name: node.getText(), offset: node.getStart(), reason: 'is exported' });
  for (const node of valueImports) {
    const symbol = Node.isIdentifier(node) ? symbolOf(node) : undefined;
    if (symbol && !used.has(symbol)) escapes.push({ name: node.getText(), offset: node.getStart(), reason: 'is imported but not used in the script' });
  }
  escapes.sort((a, b) => a.offset - b.offset);
  return { ...(escapes[0] ? { escape: escapes[0] } : {}), names: [...new Set([...tracked.values()].map(node => node.getText()))] };
}

/**
 * The first way a Daytona binding leaves a component's scripts, or undefined
 * when every one stays inside them. Any whole-word occurrence of a Daytona
 * binding's name outside the script blocks (markup, text, styles) counts.
 */
export function componentEscape(component: ComponentSource, sources: readonly SourceFile[], receivers: Receivers, mapping: Mapping): Escape | undefined {
  const results = sources.map(source => sourceEscape(source, receivers, mapping));
  const outside = outsideScripts(component);
  const names = [...new Set(results.flatMap(result => result.names))];
  const markup = names.flatMap(name => {
    const match = new RegExp(`(?<![\\w$])${name.replace(/[$]/g, '\\$')}(?![\\w$])`).exec(outside);
    return match ? [{ name, offset: match.index, reason: 'is referenced outside the script blocks' }] : [];
  });
  // Markup the tool cannot read: a template in another file, or identifier
  // escapes (`d\u0061ytona`) that hide a name from the whole-word search.
  const external: Escape[] = component.externalMarkup ? [{ name: `<template src="${component.externalMarkup.src}">`,
    offset: component.externalMarkup.offset, reason: 'loads the markup from a file the tool does not read' }] : [];
  const escaped = names.length ? /\\u[{0-9a-fA-F]/.exec(outside) : null;
  if (escaped) external.push({ name: escaped[0], offset: escaped.index, reason: 'is an escape sequence outside the script blocks that may spell a Daytona binding' });
  return [...results.flatMap(result => result.escape ? [result.escape] : []), ...markup, ...external].sort((a, b) => a.offset - b.offset)[0];
}
