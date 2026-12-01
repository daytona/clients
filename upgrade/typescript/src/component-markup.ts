/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Node } from 'ts-morph';
import type { SourceFile } from 'ts-morph';
import type { MarkupAccess, Range } from './components.js';
import { markupAccesses } from './components.js';
import type { Item, Mapping } from './model.js';
import type { Receivers } from './receivers.js';

/** The name node of a top-level binding of source (destructured ones included), if it declares one with that name. */
function bindingName(source: SourceFile, name: string): Node | undefined {
  const declaration = source.getLocal(name)?.getDeclarations()[0];
  if (Node.isImportSpecifier(declaration)) return declaration.getAliasNode() ?? declaration.getNameNode();
  if (Node.isImportClause(declaration)) return declaration.getDefaultImport();
  if (Node.isVariableDeclaration(declaration) || Node.isBindingElement(declaration) || Node.isNamespaceImport(declaration) ||
    Node.isFunctionDeclaration(declaration) || Node.isClassDeclaration(declaration) || Node.isParameterDeclaration(declaration)) {
    const node = declaration.getNameNode();
    return node && Node.isIdentifier(node) ? node : undefined;
  }
  return undefined;
}

function location(text: string, offset: number): { readonly line: number; readonly column: number } {
  const before = text.slice(0, offset).split(/\r\n|[\n\r\u2028\u2029]/u);
  return { line: before.length, column: (before.at(-1)?.length ?? 0) + 1 };
}

export const MARKUP_BLOCKED = 'Component markup uses a client member SDK 2.x moved to .v0 (see the fixme items) on a value the tool cannot prove is not a Daytona client; markup is not migrated, so this file was left unchanged. Migrate it manually.';

/**
 * Markup is never rewritten, and the analysis cannot prove what a markup
 * expression refers to, so a component is migrated only when its markup
 * cannot reach a moved client member. A component is blocked when its markup
 * has an access to a moved client member (markupAccesses) and either the
 * component mentions a Daytona SDK package anywhere, or that access starts at
 * a script binding the receiver analysis links to a Daytona client. A blocked
 * component is left unchanged with a file-level unsupported-file item and a
 * fixme at each access with a plain receiver.
 */
export function componentMarkupReview(options: {
  readonly file: string; readonly text: string; readonly scripts: readonly Range[];
  /** The analyzed source whose top-level bindings the markup sees, if any. */
  readonly source?: SourceFile;
  readonly receivers: Receivers; readonly mapping: Mapping;
}): readonly Item[] {
  const { file, text, source, receivers, mapping } = options;
  const accesses = markupAccesses(text, options.scripts, mapping.movedClientMembers.ts);
  if (!accesses.length) return [];
  const mentionsSdk = [...mapping.v0Modules.ts.old, mapping.v0Modules.ts.root].some(module => text.includes(module));
  const binding = (access: MarkupAccess): Node | undefined => access.root !== undefined && source ? bindingName(source, access.root) : undefined;
  const linked = (access: MarkupAccess): boolean => {
    const node = binding(access);
    return node !== undefined && (receivers.client(node) || receivers.plausible(node, access.member));
  };
  const blocking = accesses.filter(access => mentionsSdk || linked(access));
  if (!blocking.length) return [];
  const items: Item[] = [{ file, line: 0, column: 0, kind: 'unsupported-file', message: MARKUP_BLOCKED }];
  for (const access of blocking) {
    const { receiver, member } = access;
    if (receiver === undefined) continue;
    const node = receiver === access.root ? binding(access) : undefined;
    const message = node !== undefined && receivers.client(node, member)
      ? `\`${receiver}.${member}(...)\` in component markup is not migrated; use \`${receiver}.v0.${member}(...)\` (SDK 2.x moved client methods to .v0)`
      : `if \`${receiver}\` is a Daytona client, use \`${receiver}.v0.${member}(...)\` in this component markup, which is not migrated (SDK 2.x moved client methods to .v0)`;
    items.push({ file, ...location(text, access.offset), kind: 'fixme', message });
  }
  return items;
}
