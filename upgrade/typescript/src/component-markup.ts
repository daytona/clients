/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Node } from 'ts-morph';
import type { SourceFile } from 'ts-morph';
import type { ComponentSource } from './components.js';
import { markupMemberReferences } from './components.js';
import { sourceLocation } from './edits.js';
import type { Item } from './model.js';
import type { Receivers } from './receivers.js';

/** The name node of a top-level binding of source, if it declares one with that name. */
function bindingName(source: SourceFile, name: string): Node | undefined {
  const declaration = source.getLocal(name)?.getDeclarations()[0];
  if (Node.isImportSpecifier(declaration)) return declaration.getAliasNode() ?? declaration.getNameNode();
  if (Node.isVariableDeclaration(declaration) || Node.isImportClause(declaration) || Node.isNamespaceImport(declaration) ||
    Node.isFunctionDeclaration(declaration) || Node.isClassDeclaration(declaration)) {
    const node = Node.isImportClause(declaration) ? declaration.getDefaultImport() : declaration.getNameNode();
    return node && Node.isIdentifier(node) ? node : undefined;
  }
  return undefined;
}

/**
 * Markup is never rewritten, so a client call there that would move to .v0
 * gets a manual item: the script's client bindings, proven or plausible, used
 * as `client.member` in the component's markup.
 */
export function componentMarkupItems(source: SourceFile, component: ComponentSource, receivers: Receivers,
  members: readonly string[], root: string): readonly Item[] {
  if (!component.markup) return [];
  const items: Item[] = [];
  for (const reference of markupMemberReferences(component, members)) {
    const binding = bindingName(source, reference.name);
    if (!binding) continue;
    const { name, member } = reference;
    const message = receivers.client(binding, member)
      ? `\`${name}.${member}(...)\` in component markup is not migrated; use \`${name}.v0.${member}(...)\` (SDK 2.x moved client methods to .v0)`
      : receivers.plausible(binding, member)
        ? `if \`${name}\` is a Daytona client, use \`${name}.v0.${member}(...)\` in this component markup, which is not migrated (SDK 2.x moved client methods to .v0)`
        : undefined;
    if (message) items.push({ ...sourceLocation(source, reference.offset, root), kind: 'fixme', message });
  }
  return items;
}
