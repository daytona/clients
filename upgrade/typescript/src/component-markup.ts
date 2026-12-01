/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Node } from 'ts-morph';
import type { SourceFile } from 'ts-morph';
import type { ComponentSource } from './components.js';
import { markupMemberReferences } from './components.js';
import { sourceLocation } from './edits.js';
import type { Item, Mapping } from './model.js';
import { hasDaytonaImport } from './bindings.js';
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

function plausibleMessage(name: string, member: string): string {
  return `if \`${name}\` is a Daytona client, use \`${name}.v0.${member}(...)\` in this component markup, which is not migrated (SDK 2.x moved client methods to .v0)`;
}

/**
 * Markup is never rewritten, so a client call there that would move to .v0
 * gets a manual item: the script's client bindings, proven or plausible, used
 * as `client.member` in the component's markup.
 */
export function componentMarkupItems(source: SourceFile, component: ComponentSource, receivers: Receivers,
  mapping: Mapping, root: string): readonly Item[] {
  if (!component.markup) return [];
  const items: Item[] = [];
  // A Vue template also sees the component instance (Options API data,
  // methods, what setup() returns), which no top-level binding names: in a
  // component whose script imports Daytona, such a name may be a client.
  const instanceNames = /\.vue$/i.test(component.component) && hasDaytonaImport(source, mapping);
  for (const reference of markupMemberReferences(component, mapping.movedClientMembers.ts)) {
    const binding = bindingName(source, reference.name);
    const { name, member } = reference;
    const unbound = binding === undefined && instanceNames && source.getLocal(name) === undefined;
    const message = binding === undefined
      ? unbound ? plausibleMessage(name, member) : undefined
      : receivers.client(binding, member)
      ? `\`${name}.${member}(...)\` in component markup is not migrated; use \`${name}.v0.${member}(...)\` (SDK 2.x moved client methods to .v0)`
      : receivers.plausible(binding, member) ? plausibleMessage(name, member) : undefined;
    if (message) items.push({ ...sourceLocation(source, reference.offset, root), kind: 'fixme', message });
  }
  return items;
}
