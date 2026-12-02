/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Node, SyntaxKind, VariableDeclarationKind } from 'ts-morph';
import type { Identifier, SourceFile, Symbol as TsMorphSymbol, ts } from 'ts-morph';
import { daytonaModule } from './bindings.js';
import type { ComponentSource } from './components.js';
import { outsideScripts } from './components.js';
import type { Mapping } from './model.js';
import type { Receivers } from './receivers.js';

// Markup is never rewritten, so a component is migrated only when this can be
// proved from its scripts alone: every Daytona binding stays inside the
// script blocks.
//
// Daytona bindings are a script's Daytona imports, bindings the receiver
// analysis proves or finds plausible as Daytona clients, and, transitively,
// bindings declared with a Daytona binding in their type (annotation, type
// argument or assertion) or initialized with a construction or call of one
// (`new Daytona()`) or with any value read through a member of one
// (`await daytona.create()`, `daytonaStore.client`, `Astro.locals.daytona`):
// the tool cannot tell a 0.x result from a client, so every derived value is
// held to the same rule. A value may also be used where only a primitive comes
// out (a condition, `!`, a comparison or arithmetic, an untagged template
// literal), and passed, when it is not itself a client, to a method of a
// proven Daytona binding (`daytona.delete(sandbox)`, `daytona.create({ image
// })`, `Image.base(name)`); the parameters of functions passed to such calls
// become Daytona bindings.
//
// Every allowance that trusts what a binding is relies only on proven ones: a
// direct Daytona import, or a binding the receiver analysis proves is a
// client. A binding tracked because its name or value flow makes a client
// plausible (`daytonaStore`, `useNuxtApp()`) or because of its type (typed
// props) is held to the rule but never trusted for a call.
//
// Escapes in: every Daytona binding must come from the component itself (a
// Daytona import, a project module the tool migrates too, or a value derived
// from such a binding). One that comes from props, inject / getContext, a
// framework object, a caller-filled parameter or a global may come from a
// provider the tool leaves on 0.x, so its component is left unchanged.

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

/** What an allowance may trust about a node. */
type Trust = {
  /** A direct Daytona import or a binding the receiver analysis proves is a client. */
  readonly proven: (node: Node) => boolean;
  /** A value that is a client: a construction of a Daytona import, or a proven client. */
  readonly client: (node: Node) => boolean;
};

/**
 * Whether value sits, directly or inside object and array literals, among the
 * arguments of a method call on a proven Daytona binding, and is not itself a
 * client (a client handed to a method could be stored and read elsewhere).
 */
function daytonaCallArgument(value: Node, trust: Trust): { readonly call: Node } | undefined {
  if (trust.client(value)) return undefined;
  let node = value;
  for (;;) {
    const parent = node.getParent();
    const element = Node.isPropertyAssignment(parent) && parent.getInitializer() === node || Node.isShorthandPropertyAssignment(parent) ||
      Node.isArrayLiteralExpression(parent) || Node.isObjectLiteralExpression(parent);
    if (parent && element) {
      node = parent;
      continue;
    }
    if ((Node.isCallExpression(parent) || Node.isNewExpression(parent)) && parent.getArguments().includes(node)) {
      let callee: Node | undefined = parent.getExpression();
      while (callee && (Node.isPropertyAccessExpression(callee) || Node.isElementAccessExpression(callee) || Node.isCallExpression(callee) ||
        Node.isAwaitExpression(callee) || Node.isParenthesizedExpression(callee) || Node.isNonNullExpression(callee))) callee = callee.getExpression();
      return callee && Node.isIdentifier(callee) && callee !== parent.getExpression() && trust.proven(callee) ? { call: parent } : undefined;
    }
    return undefined;
  }
}

const primitiveOperators = new Set([SyntaxKind.LessThanToken, SyntaxKind.GreaterThanToken, SyntaxKind.LessThanEqualsToken,
  SyntaxKind.GreaterThanEqualsToken, SyntaxKind.EqualsEqualsToken, SyntaxKind.ExclamationEqualsToken, SyntaxKind.EqualsEqualsEqualsToken,
  SyntaxKind.ExclamationEqualsEqualsToken, SyntaxKind.PlusToken, SyntaxKind.MinusToken, SyntaxKind.AsteriskToken, SyntaxKind.SlashToken,
  SyntaxKind.PercentToken, SyntaxKind.InstanceOfKeyword, SyntaxKind.InKeyword]);

/** Whether a sink turns the value into a primitive or a branch, never handing the value itself on. */
function primitiveSink(sink: Node, value: Node): boolean {
  if (Node.isExpressionStatement(sink) || Node.isVoidExpression(sink) || Node.isTypeOfExpression(sink)) return true;
  // A tag function receives the value itself.
  if (Node.isTemplateSpan(sink)) return !Node.isTaggedTemplateExpression(sink.getParent()?.getParent());
  if (Node.isPrefixUnaryExpression(sink)) return sink.getOperatorToken() === SyntaxKind.ExclamationToken;
  if (Node.isBinaryExpression(sink)) return primitiveOperators.has(sink.getOperatorToken().getKind());
  if (Node.isIfStatement(sink) || Node.isWhileStatement(sink) || Node.isDoStatement(sink)) return sink.getExpression() === value;
  if (Node.isForStatement(sink)) return sink.getCondition() === value;
  if (Node.isConditionalExpression(sink)) return sink.getCondition() === value;
  return false;
}

/** Where one reference to a Daytona binding sits. */
function classify(id: Identifier, trust: Trust): Classified {
  const parent = id.getParent();
  if (Node.isShorthandPropertyAssignment(parent)) {
    const argument = trust.client(id) ? undefined : daytonaCallArgument(parent, trust);
    return argument ? callbackParameters(argument.call) : { escape: 'is stored in an object' };
  }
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
  // Value positions: follow member, call and construction chains. Every value
  // read through them is a Daytona value too.
  let value: Node = id;
  let derived = false;
  let callbacks: Node[] = [];
  for (;;) {
    const next = value.getParent();
    if ((Node.isPropertyAccessExpression(next) || Node.isElementAccessExpression(next)) && next.getExpression() === value) {
      const member = Node.isPropertyAccessExpression(next) ? next.getName() : next.getArgumentExpression()?.asKind(SyntaxKind.StringLiteral)?.getLiteralValue();
      if (member === undefined || member === 'constructor' || member === 'prototype' || member === '__proto__') {
        return { escape: 'is read through a member the tool cannot follow' };
      }
      derived = true;
    } else if ((Node.isCallExpression(next) || Node.isNewExpression(next)) && next.getExpression() === value) {
      derived = true;
      callbacks = [...callbacks, next];
    } else if (!((Node.isParenthesizedExpression(next) || Node.isNonNullExpression(next) || Node.isAwaitExpression(next) ||
      Node.isAsExpression(next) || Node.isSatisfiesExpression(next) || Node.isTypeAssertion(next)) && next.getExpression() === value)) break;
    value = next;
  }
  // Functions handed to a call on a Daytona value receive Daytona values.
  const parameters = callbacks.flatMap(call => callbackParameters(call).track ?? []);
  const sink = value.getParentOrThrow();
  const result = (classified: Classified): Classified => 'escape' in classified ? classified
    : { track: [...(classified.track ?? []), ...parameters] };
  if (primitiveSink(sink, value)) return result({});
  if ((Node.isVariableDeclaration(sink) || Node.isBindingElement(sink) || Node.isParameterDeclaration(sink)) && sink.getInitializer() === value) {
    if (!derived) return { escape: 'is aliased' };
    return result({ track: boundNames(sink) });
  }
  // `for (const item of await daytona.list())`: the loop variable is a Daytona binding.
  if (Node.isForOfStatement(sink) && sink.getExpression() === value) {
    const list = sink.getInitializer();
    if (Node.isVariableDeclarationList(list)) return result({ track: list.getDeclarations().flatMap(declaration => boundNames(declaration)) });
  }
  const argument = daytonaCallArgument(value, trust);
  if (argument) return result(callbackParameters(argument.call));
  return { escape: sinkReason(sink, value) };
}

/** The parameters of the functions passed to a call, which may receive Daytona values. */
function callbackParameters(call: Node): { readonly track?: readonly Node[] } {
  if (!Node.isCallExpression(call) && !Node.isNewExpression(call)) return {};
  const parameters = (call.getArguments() ?? []).flatMap(argument => Node.isArrowFunction(argument) || Node.isFunctionExpression(argument)
    ? argument.getParameters().flatMap(parameter => boundNames(parameter)) : []);
  return parameters.length ? { track: parameters } : {};
}

/**
 * Whether an imported binding is a Daytona import, or resolves (through
 * aliases, re-exports, `export *` and `export default`) to a value made in a
 * project module the run rewrites: a construction, call or read rooted at a
 * Daytona import of a rewritten file, followed transitively. A forwarded
 * value from any other file, a global or a registry read is not.
 */
function importMadeInside(name: Identifier, migrated: (path: string) => boolean, mapping: Mapping): boolean {
  const seen = new Set<Node>();
  const daytonaImport = (declaration: Node): boolean => {
    const statement = declaration.getFirstAncestorByKind(SyntaxKind.ImportDeclaration);
    return statement !== undefined && daytonaModule(statement.getModuleSpecifierValue(), mapping) &&
      migrated(statement.getSourceFile().getFilePath());
  };
  const symbolInside = (symbol: TsMorphSymbol | undefined): boolean => {
    if (!symbol) return false;
    const declarations = symbol.getDeclarations();
    if (declarations.some(declaration => Node.isImportSpecifier(declaration) || Node.isImportClause(declaration) || Node.isNamespaceImport(declaration))) {
      const direct = declarations.find(declaration => daytonaImport(declaration));
      if (direct) return true;
      return symbolInside(symbol.getAliasedSymbol());
    }
    if (Node.isExportSpecifier(declarations[0])) return symbolInside(symbol.getAliasedSymbol());
    return declarations.length > 0 && declarations.every(declaration => declarationInside(declaration));
  };
  /**
   * A member a project file declares (a member of a user class, say a
   * subclass of the client) is judged by itself: whatever it returns is
   * what the read yields. undefined for a member the SDK or no source declares.
   */
  const memberInside = (symbol: TsMorphSymbol | undefined): boolean | undefined => {
    const declarations = symbol?.getDeclarations() ?? [];
    const project = declarations.filter(declaration => !declaration.getSourceFile().isDeclarationFile() &&
      !/[\\/]node_modules[\\/]/.test(declaration.getSourceFile().getFilePath()));
    if (!project.length) return undefined;
    return project.length === declarations.length && project.every(declaration => {
      if (seen.has(declaration)) return false;
      seen.add(declaration);
      if (!migrated(declaration.getSourceFile().getFilePath())) return false;
      if (Node.isPropertyDeclaration(declaration)) {
        const writes = assignedValues(declaration);
        return writes !== undefined && writes.every(written => valueInside(written)) && valueInside(declaration.getInitializer());
      }
      if (Node.isMethodDeclaration(declaration) || Node.isGetAccessorDeclaration(declaration)) return returnsInside(declaration);
      return false;
    });
  };
  const valueInside = (start: Node | undefined): boolean => {
    let node = start;
    for (;;) {
      if (Node.isAwaitExpression(node) || Node.isParenthesizedExpression(node) || Node.isNonNullExpression(node) ||
        Node.isAsExpression(node) || Node.isSatisfiesExpression(node) || Node.isTypeAssertion(node) ||
        Node.isCallExpression(node) || Node.isNewExpression(node)) {
        node = node.getExpression();
      } else if (Node.isElementAccessExpression(node)) {
        const judged = memberInside(node.getArgumentExpression()?.getSymbol());
        if (judged !== undefined) return judged;
        node = node.getExpression();
      } else if (Node.isPropertyAccessExpression(node)) {
        // A member of a namespace import is decided by what it names.
        const object = node.getExpression();
        const namespace = Node.isIdentifier(object) && object.getSymbol()?.getDeclarations().some(Node.isNamespaceImport);
        if (namespace && !object.getSymbol()?.getDeclarations().some(declaration => daytonaImport(declaration))) {
          return symbolInside(node.getNameNode().getSymbol());
        }
        const judged = memberInside(node.getNameNode().getSymbol());
        if (judged !== undefined) return judged;
        node = object;
      } else break;
    }
    return Node.isIdentifier(node) && symbolInside(node.getSymbol());
  };
  const returnsInside = (fn: Node): boolean => {
    if (Node.isArrowFunction(fn) && !Node.isBlock(fn.getBody())) return valueInside(fn.getBody());
    const returns = fn.getDescendantsOfKind(SyntaxKind.ReturnStatement).filter(statement =>
      statement.getFirstAncestor(node => Node.isFunctionLikeDeclaration(node)) === fn);
    return returns.length > 0 && returns.every(statement => valueInside(statement.getExpression()));
  };
  function declarationInside(declaration: Node): boolean {
    if (seen.has(declaration)) return false;
    seen.add(declaration);
    if (!migrated(declaration.getSourceFile().getFilePath())) return false;
    if (Node.isVariableDeclaration(declaration)) {
      const value = declaration.getInitializer();
      // A `let` / `var` written after its initializer (here, in a setter or
      // anywhere else) holds whatever was written last: every written value
      // must be made inside too.
      const writes = assignedValues(declaration);
      if (writes === undefined || !writes.every(written => valueInside(written))) return false;
      if (Node.isArrowFunction(value) || Node.isFunctionExpression(value)) return writes.length === 0 && returnsInside(value);
      return valueInside(value);
    }
    if (Node.isFunctionDeclaration(declaration)) return assignedValues(declaration)?.length === 0 && returnsInside(declaration);
    if (Node.isExportAssignment(declaration)) return valueInside(declaration.getExpression());
    if (Node.isClassDeclaration(declaration)) {
      // A constructor that returns an object replaces the instance `new` makes.
      const replaces = declaration.getConstructors().some(constructor => constructor.getDescendantsOfKind(SyntaxKind.ReturnStatement)
        .some(statement => statement.getExpression() !== undefined && statement.getFirstAncestor(node => Node.isFunctionLikeDeclaration(node)) === constructor));
      return !replaces && assignedValues(declaration)?.length === 0 && valueInside(declaration.getExtends()?.getExpression());
    }
    return false;
  }
  return symbolInside(name.getSymbol());
}

const assignmentOperators = new Set([SyntaxKind.EqualsToken, SyntaxKind.PlusEqualsToken, SyntaxKind.MinusEqualsToken,
  SyntaxKind.AsteriskEqualsToken, SyntaxKind.SlashEqualsToken, SyntaxKind.PercentEqualsToken, SyntaxKind.AsteriskAsteriskEqualsToken,
  SyntaxKind.LessThanLessThanEqualsToken, SyntaxKind.GreaterThanGreaterThanEqualsToken, SyntaxKind.GreaterThanGreaterThanGreaterThanEqualsToken,
  SyntaxKind.AmpersandEqualsToken, SyntaxKind.BarEqualsToken, SyntaxKind.CaretEqualsToken, SyntaxKind.AmpersandAmpersandEqualsToken,
  SyntaxKind.BarBarEqualsToken, SyntaxKind.QuestionQuestionEqualsToken]);

/**
 * The values written to a binding after its declaration: [] for a `const`, a
 * binding never written again, or a function or class never reassigned;
 * undefined when a write's value cannot be named (a compound assignment,
 * `++` / `--`, a destructuring or loop target, a write to a function or class
 * name).
 */
function assignedValues(declaration: Node): readonly Node[] | undefined {
  const list = declaration.getParent();
  if (Node.isVariableDeclaration(declaration) && Node.isVariableDeclarationList(list) &&
    list.getDeclarationKind() === VariableDeclarationKind.Const) return [];
  const name = (declaration as Node & { getNameNode?: () => Node | undefined }).getNameNode?.();
  if (!name || !Node.isIdentifier(name)) return Node.isVariableDeclaration(declaration) ? undefined : [];
  const values = writtenValues(name);
  if (values === undefined) return undefined;
  // A function or class reassigned (legal in JavaScript) is not judged by its body.
  if (!Node.isVariableDeclaration(declaration) && !Node.isPropertyDeclaration(declaration) && values.length) return undefined;
  return values;
}

/** Whether target sits inside an assignment or loop pattern (a destructuring target), not as the whole target. */
function inPattern(target: Node): boolean {
  let node = target;
  for (;;) {
    const parent = node.getParent();
    if (!parent) return false;
    if (Node.isBinaryExpression(parent) && assignmentOperators.has(parent.getOperatorToken().getKind()) && parent.getLeft() === node) {
      if (node !== target) return true;
      node = parent;
      continue;
    }
    if ((Node.isForOfStatement(parent) || Node.isForInStatement(parent)) && parent.getInitializer() === node) return node !== target;
    const pattern = Node.isObjectLiteralExpression(parent) || Node.isArrayLiteralExpression(parent) || Node.isPropertyAssignment(parent) ||
      Node.isShorthandPropertyAssignment(parent) || Node.isSpreadElement(parent) || Node.isSpreadAssignment(parent) ||
      Node.isParenthesizedExpression(parent) || Node.isNonNullExpression(parent) || Node.isAsExpression(parent) ||
      Node.isTypeAssertion(parent) || Node.isSatisfiesExpression(parent) ||
      Node.isBinaryExpression(parent) && parent.getOperatorToken().getKind() === SyntaxKind.EqualsToken && parent.getLeft() === node;
    if (!pattern) return false;
    node = parent;
  }
}

/** The values written to the binding or member named by name, as for assignedValues. */
function writtenValues(name: Identifier): readonly Node[] | undefined {
  const values: Node[] = [];
  for (const reference of name.findReferencesAsNodes()) {
    if (reference === name) continue;
    let target: Node = reference;
    // `obj.member` and `this.member` are the targets of a member write.
    const access = target.getParent();
    if (Node.isPropertyAccessExpression(access) && access.getNameNode() === target) target = access;
    // Wrappers TypeScript accepts on an assignment target: `(x)`, `x!`, `(x as T)`, `(<T>x)`, `(x satisfies T)`.
    for (;;) {
      const wrapper = target.getParent();
      if ((Node.isParenthesizedExpression(wrapper) || Node.isNonNullExpression(wrapper) || Node.isAsExpression(wrapper) ||
        Node.isTypeAssertion(wrapper) || Node.isSatisfiesExpression(wrapper)) && wrapper.getExpression() === target) target = wrapper;
      else break;
    }
    if (inPattern(target)) return undefined;
    const parent = target.getParent();
    if (Node.isBinaryExpression(parent) && parent.getLeft() === target && assignmentOperators.has(parent.getOperatorToken().getKind())) {
      if (parent.getOperatorToken().getKind() !== SyntaxKind.EqualsToken) return undefined;
      values.push(parent.getRight());
    } else if ((Node.isPrefixUnaryExpression(parent) || Node.isPostfixUnaryExpression(parent)) &&
      [SyntaxKind.PlusPlusToken, SyntaxKind.MinusMinusToken].includes(parent.getOperatorToken())) return undefined;
    else if (Node.isDeleteExpression(parent)) return undefined;
    else if ((Node.isForOfStatement(parent) || Node.isForInStatement(parent)) && parent.getInitializer() === target) return undefined;
  }
  return values;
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
function sourceEscape(source: SourceFile, receivers: Receivers, mapping: Mapping, migrated: (path: string) => boolean): {
  readonly escape?: Escape; readonly escapeIn?: Escape; readonly names: readonly string[];
} {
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
  // Only direct Daytona imports are trusted; everything seeded below is held to the rule but never trusted.
  const importSymbols = new Set([...tracked.keys()]);
  for (const declaration of source.getImportDeclarations()) {
    const clause = declaration.getImportClause();
    for (const name of [clause?.getDefaultImport(), clause?.getNamespaceImport(),
      ...declaration.getNamedImports().map(specifier => specifier.getAliasNode() ?? specifier.getNameNode())]) {
      if (name && (receivers.client(name) || receivers.plausible(name))) track(name);
    }
  }
  // Clients from elsewhere: proven or plausible.
  for (const declaration of [...source.getDescendantsOfKind(SyntaxKind.VariableDeclaration), ...source.getDescendantsOfKind(SyntaxKind.BindingElement),
    ...source.getDescendantsOfKind(SyntaxKind.Parameter)]) {
    for (const name of boundNames(declaration)) if (receivers.client(name) || receivers.plausible(name)) track(name);
  }
  const unwrap = (start: Node): Node => {
    let node = start;
    while (Node.isAwaitExpression(node) || Node.isParenthesizedExpression(node) || Node.isNonNullExpression(node) ||
      Node.isAsExpression(node) || Node.isSatisfiesExpression(node) || Node.isTypeAssertion(node)) node = node.getExpression();
    return node;
  };
  const isImport = (node: Node): boolean => {
    const symbol = Node.isIdentifier(node) ? symbolOf(node) : undefined;
    return symbol !== undefined && importSymbols.has(symbol);
  };
  const trust: Trust = {
    proven: node => isImport(node) || receivers.client(node),
    client: start => {
      const node = unwrap(start);
      if (Node.isNewExpression(node)) {
        let callee: Node = node.getExpression();
        while (Node.isPropertyAccessExpression(callee) || Node.isElementAccessExpression(callee)) callee = callee.getExpression();
        if (isImport(callee)) return true;
      }
      // Only proven methods take arguments here, and a proven Daytona method
      // does not hand an argument on, so a merely plausible value (any
      // unresolved value, without installed types) is not refused.
      return receivers.client(node);
    },
  };
  const identifiers = source.getDescendantsOfKind(SyntaxKind.Identifier);
  const used = new Set<ts.Symbol>();
  // An escape can turn into an allowed use once more bindings are tracked
  // (an argument to a call on a binding found later), so escapes are only
  // final at the fixed point.
  const results = new Map<Identifier, Classified>();
  for (let changed = true; changed;) {
    changed = false;
    for (const id of identifiers) {
      const previous = results.get(id);
      if (previous && !('escape' in previous) || isDeclarationName(id)) continue;
      const parent = id.getParent();
      const symbol = Node.isShorthandPropertyAssignment(parent)
        ? source.getProject().getTypeChecker().compilerObject.getShorthandAssignmentValueSymbol(parent.compilerNode)
        : Node.isExportSpecifier(parent)
          ? source.getProject().getTypeChecker().compilerObject.getExportSpecifierLocalTargetSymbol(parent.compilerNode)
          : symbolOf(id);
      if (!symbol || !tracked.has(symbol)) continue;
      used.add(symbol);
      const result = classify(id, trust);
      results.set(id, result);
      if (!('escape' in result)) {
        changed = true;
        for (const node of result.track ?? []) track(node);
      }
    }
  }
  for (const [id, result] of results) if ('escape' in result) escapes.push({ name: id.getText(), offset: id.getStart(), reason: result.escape });
  for (const node of tracked.values()) if (isExported(node)) escapes.push({ name: node.getText(), offset: node.getStart(), reason: 'is exported' });
  // Escapes in: a Daytona value that enters the component from outside (props,
  // inject / getContext, framework or store objects, globals, parameters a
  // caller fills) may come from a provider the tool leaves on 0.x, so the
  // component cannot be migrated on its own.
  const origins = new Map<ts.Symbol, boolean>();
  const rootOf = (start: Node | undefined): Node | undefined => {
    let node = start;
    for (;;) {
      if (Node.isAwaitExpression(node) || Node.isParenthesizedExpression(node) || Node.isNonNullExpression(node) || Node.isAsExpression(node) ||
        Node.isSatisfiesExpression(node) || Node.isTypeAssertion(node) || Node.isPropertyAccessExpression(node) ||
        Node.isElementAccessExpression(node) || Node.isCallExpression(node) || Node.isNewExpression(node)) node = node.getExpression();
      else return node;
    }
  };
  const fromInside = (start: Node | undefined): boolean => {
    const root = rootOf(start);
    const symbol = Node.isIdentifier(root) ? symbolOf(root) : undefined;
    return symbol !== undefined && tracked.has(symbol) && local(symbol);
  };
  const parameterInside = (parameter: Node): boolean => {
    // A callback of a call on a value made in the component.
    const fn = parameter.getParent();
    const call = fn?.getParent();
    return (Node.isArrowFunction(fn) || Node.isFunctionExpression(fn)) && (Node.isCallExpression(call) || Node.isNewExpression(call)) &&
      call.getArguments().includes(fn) && fromInside(call.getExpression());
  };
  function local(symbol: ts.Symbol): boolean {
    const known = origins.get(symbol);
    if (known !== undefined) return known;
    origins.set(symbol, false);
    const name = tracked.get(symbol);
    const declaration = name?.getParent();
    let inside = false;
    if (Node.isImportSpecifier(declaration) || Node.isImportClause(declaration) || Node.isNamespaceImport(declaration)) {
      // A Daytona import, or a binding made (not just forwarded) in a project
      // module the run rewrites too.
      inside = Node.isIdentifier(name) && importMadeInside(name, migrated, mapping);
    } else if (Node.isVariableDeclaration(declaration)) {
      const loop = declaration.getParent()?.getParent();
      inside = Node.isForOfStatement(loop) ? fromInside(loop.getExpression()) : fromInside(declaration.getInitializer());
    } else if (Node.isBindingElement(declaration)) {
      // The destructured value, not a default, decides.
      const top = declaration.getAncestors().find(node => Node.isVariableDeclaration(node) || Node.isParameterDeclaration(node));
      inside = Node.isVariableDeclaration(top) ? fromInside(top.getInitializer()) : top !== undefined && parameterInside(top);
    } else if (Node.isParameterDeclaration(declaration)) inside = parameterInside(declaration);
    else if (Node.isInterfaceDeclaration(declaration) || Node.isTypeAliasDeclaration(declaration) || Node.isTypeParameterDeclaration(declaration)) inside = true;
    origins.set(symbol, inside);
    return inside;
  }
  const escapesIn: Escape[] = [];
  for (const [symbol, node] of tracked) if (!local(symbol)) escapesIn.push({ name: node.getText(), offset: node.getStart(), reason: 'comes from outside the component' });
  // Astro types `Astro.props` with the frontmatter's `Props` type: one that
  // mentions a Daytona binding brings a Daytona value in.
  if (/\.astro\.daytona-upgrade(?:-\d+)?\.ts$/.test(source.getFilePath())) {
    for (const node of tracked.values()) {
      const declaration = node.getParent();
      if (node.getText() === 'Props' && (Node.isInterfaceDeclaration(declaration) || Node.isTypeAliasDeclaration(declaration))) {
        escapesIn.push({ name: 'Props', offset: node.getStart(), reason: 'comes from outside the component' });
      }
    }
  }
  // A client member read on a value that no binding of the component holds
  // (`useNuxtApp().$daytona.create()`, a global `daytona.list()`).
  const moved = new Set(mapping.movedClientMembers.ts);
  for (const access of [...source.getDescendantsOfKind(SyntaxKind.PropertyAccessExpression), ...source.getDescendantsOfKind(SyntaxKind.ElementAccessExpression)]) {
    const member = Node.isPropertyAccessExpression(access) ? access.getName() : access.getArgumentExpression()?.asKind(SyntaxKind.StringLiteral)?.getLiteralValue();
    if (member === undefined || !moved.has(member)) continue;
    const object = access.getExpression();
    const root = rootOf(object);
    const symbol = Node.isIdentifier(root) ? symbolOf(root) : undefined;
    if (symbol !== undefined && tracked.has(symbol)) continue;
    if (receivers.client(object, member) || receivers.plausible(object, member)) {
      escapesIn.push({ name: object.getText(), offset: object.getStart(), reason: 'comes from outside the component' });
    }
  }
  for (const node of valueImports) {
    const symbol = Node.isIdentifier(node) ? symbolOf(node) : undefined;
    if (symbol && !used.has(symbol)) escapes.push({ name: node.getText(), offset: node.getStart(), reason: 'is imported but not used in the script' });
  }
  escapes.sort((a, b) => a.offset - b.offset);
  escapesIn.sort((a, b) => a.offset - b.offset);
  return { ...(escapes[0] ? { escape: escapes[0] } : {}), ...(escapesIn[0] ? { escapeIn: escapesIn[0] } : {}),
    names: [...new Set([...tracked.values()].map(node => node.getText()))] };
}

/**
 * The first way a Daytona binding leaves a component's scripts, or undefined
 * when every one stays inside them. Any whole-word occurrence of a Daytona
 * binding's name outside the script blocks (markup, text, styles) counts.
 */
export function componentEscape(component: ComponentSource, sources: readonly SourceFile[], receivers: Receivers, mapping: Mapping,
  migrated: (path: string) => boolean): Escape | undefined {
  const results = sources.map(source => sourceEscape(source, receivers, mapping, migrated));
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
  // Any template element with a src attribute anywhere outside the scripts,
  // whatever its case, quoting or closing form.
  const template = /<template\b(?:[^>"']|"[^"]*"|'[^']*')*?\ssrc\s*=/i.exec(outside);
  if (template && !component.externalMarkup) external.push({ name: '<template src>', offset: template.index,
    reason: 'loads the markup from a file the tool does not read' });
  const escaped = names.length ? /\\u[{0-9a-fA-F]/.exec(outside) : null;
  if (escaped) external.push({ name: escaped[0], offset: escaped.index, reason: 'is an escape sequence outside the script blocks that may spell a Daytona binding' });
  // A use that leaves the component is named first; a value that only comes
  // in from outside is named when nothing leaves.
  return [...results.flatMap(result => result.escape ? [result.escape] : []), ...markup, ...external].sort((a, b) => a.offset - b.offset)[0] ??
    results.flatMap(result => result.escapeIn ? [result.escapeIn] : []).sort((a, b) => a.offset - b.offset)[0];
}
