/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { applyEdits } from './edits.js';
import type { Edit, Item } from './model.js';
import { UpgradeError } from './model.js';

// Vue, Svelte and Astro components: each group of script blocks is analyzed as
// one virtual TypeScript/JavaScript source whose text is the component with
// everything outside those blocks blanked (line breaks kept). Offsets, lines
// and columns are the component's own, and edits are spliced back into the
// blocks only, so markup stays byte-identical.

export const componentFile = /\.(?:vue|svelte|astro)$/i;
export type Range = { readonly start: number; readonly end: number };
type Extension = '.ts' | '.tsx' | '.js' | '.jsx';
/** markup: whether the component's markup sees the group's top-level bindings. */
type Group = { readonly blocks: readonly Range[]; readonly extension: Extension; readonly markup: boolean };
type Tag = { readonly name: string; readonly attributes: ReadonlyMap<string, string>; readonly end: number; readonly selfClosing: boolean };
export type ComponentSource = {
  readonly component: string; readonly path: string; readonly text: string; readonly masked: string; readonly blocks: readonly Range[];
  /** Whether the markup sees this source's top-level bindings. */
  readonly markup: boolean;
  /** The script blocks of every source of the component. */
  readonly allBlocks: readonly Range[];
};

const voidElements = new Set(['area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input', 'link', 'meta', 'param', 'source', 'track', 'wbr']);
const rawElements = new Set(['script', 'style', 'textarea', 'title']);
const scriptTypes = new Set(['module', 'text/javascript', 'application/javascript', 'text/typescript', 'application/typescript']);
const lineBreak = /[\n\r\u2028\u2029]/u;

class Malformed extends Error {}

function skipString(text: string, index: number): number {
  const quote = text[index];
  for (let cursor = index + 1; cursor < text.length; cursor++) {
    const char = text[cursor];
    if (char === '\\') cursor++;
    else if (quote === '`' && char === '$' && text[cursor + 1] === '{') cursor = skipExpression(text, cursor + 1) - 1;
    else if (char === quote) return cursor + 1;
    else if (quote !== '`' && (char === '\n' || char === '\r')) throw new Malformed();
  }
  throw new Malformed();
}

// After one of these characters (or `=>`), `/` starts a regular expression
// and `<` followed by a letter starts a markup element (Astro and Svelte
// expressions); after anything else they are operators or type arguments.
const operandStart = /[(,=:[!&|?{};>]/;

function skipRegularExpression(text: string, index: number): number {
  let inClass = false;
  for (let cursor = index + 1; cursor < text.length; cursor++) {
    const char = text[cursor];
    if (char === '\\') cursor++;
    else if (char === '[') inClass = true;
    else if (char === ']') inClass = false;
    else if (char === '/' && !inClass) return cursor + 1;
    else if (char === '\n' || char === '\r') throw new Malformed();
  }
  throw new Malformed();
}

/** The index after the `}` matching the `{` at index, skipping strings, templates, comments, regular expressions and markup. */
function skipExpression(text: string, index: number): number {
  // Svelte's block closers ({/if}, {/each}, ...) are not regular expressions.
  const closer = /^\{\/(?:if|each|await|key|snippet)\s*\}/.exec(text.slice(index, index + 32));
  if (closer) return index + closer[0].length;
  let depth = 0;
  let previous = '';
  for (let cursor = index; cursor < text.length; cursor++) {
    const char = text.charAt(cursor);
    if (/\s/.test(char)) continue;
    if (char === '"' || char === "'" || char === '`') cursor = skipString(text, cursor) - 1;
    else if (char === '/' && text[cursor + 1] === '/') {
      while (cursor < text.length && !lineBreak.test(text.charAt(cursor))) cursor++;
      continue;
    } else if (char === '/' && text[cursor + 1] === '*') {
      const end = text.indexOf('*/', cursor + 2);
      if (end < 0) throw new Malformed();
      cursor = end + 1;
      continue;
    } else if (char === '/' && operandStart.test(previous)) cursor = skipRegularExpression(text, cursor) - 1;
    else if (startsTag(text, cursor) && operandStart.test(previous)) {
      const tag = tagAt(text, cursor, true);
      cursor = (tag.selfClosing || voidElements.has(tag.name) ? tag.end
        : rawElements.has(tag.name) ? rawContent(text, tag.end, tag.name).close
        : walkMarkup(text, tag.end, { braces: true, mustache: false, stopAt: tag.name, onScript: () => undefined })) - 1;
    } else if (char === '{') depth++;
    else if (char === '}' && --depth === 0) return cursor + 1;
    previous = text.charAt(cursor);
  }
  throw new Malformed();
}

function startsTag(text: string, index: number): boolean {
  return text[index] === '<' && /[A-Za-z]/.test(text[index + 1] ?? '');
}

function tagAt(text: string, index: number, braces: boolean, quotedBraces = false): Tag {
  const name = /^<([A-Za-z][\w:.-]*)/.exec(text.slice(index, index + 256))?.[1];
  if (name === undefined) throw new Malformed();
  const attributes = new Map<string, string>();
  let cursor = index + name.length + 1;
  while (cursor < text.length) {
    const char = text.charAt(cursor);
    if (/\s/.test(char)) { cursor++; continue; }
    if (char === '>') return { name: name.toLowerCase(), attributes, end: cursor + 1, selfClosing: false };
    if (char === '/' && text[cursor + 1] === '>') return { name: name.toLowerCase(), attributes, end: cursor + 2, selfClosing: true };
    if (braces && char === '{') { cursor = skipExpression(text, cursor); continue; }
    if (char === '"' || char === "'") throw new Malformed();
    const attribute = /^[^\s"'<>/=]+/.exec(text.slice(cursor, cursor + 256))?.[0];
    if (attribute === undefined) { cursor++; continue; }
    cursor += attribute.length;
    while (/[ \t]/.test(text.charAt(cursor))) cursor++;
    let value = '';
    if (text[cursor] === '=') {
      cursor++;
      while (/\s/.test(text.charAt(cursor))) cursor++;
      const quote = text.charAt(cursor);
      if (quote === '"' || quote === "'") {
        // Svelte expressions may sit inside a quoted value: class="a {x ? "b" : "c"}".
        // Astro's quoted values are literal text.
        let end = cursor + 1;
        while (end < text.length && text[end] !== quote) end = quotedBraces && text[end] === '{' ? skipExpression(text, end) : end + 1;
        if (end >= text.length) throw new Malformed();
        value = text.slice(cursor + 1, end);
        cursor = end + 1;
      } else if (braces && quote === '{') {
        const end = skipExpression(text, cursor);
        value = text.slice(cursor, end);
        cursor = end;
      } else {
        value = /^[^\s>]*/.exec(text.slice(cursor))?.[0] ?? '';
        if (value.endsWith('/') && text[cursor + value.length] === '>') value = value.slice(0, -1);
        cursor += value.length;
      }
    }
    attributes.set(attribute.toLowerCase(), value);
  }
  throw new Malformed();
}

/** The range of a raw-text element's content and the index after its closing tag. */
function rawContent(text: string, start: number, name: string): { readonly end: number; readonly close: number } {
  const close = new RegExp(`</${name}(?=[\\s/>])`, 'gi');
  close.lastIndex = start;
  const match = close.exec(text);
  if (!match) throw new Malformed();
  const end = text.indexOf('>', match.index);
  if (end < 0) throw new Malformed();
  return { end: match.index, close: end + 1 };
}

/**
 * Walks markup from index, calling onScript for every script element with the
 * element depth it sits at. With stopAt, returns after that element's closing
 * tag; otherwise at the end of the text.
 */
function walkMarkup(text: string, index: number, options: {
  readonly braces: boolean; readonly mustache: boolean; readonly stopAt?: string;
  /** Svelte: {#if}, {#each}, ... blocks count as depth, and quoted attribute values hold expressions. */
  readonly logicBlocks?: boolean;
  readonly onScript: (tag: Tag, content: Range, depth: number) => void;
}): number {
  const stack: string[] = options.stopAt === undefined ? [] : [options.stopAt];
  let blocks = 0;
  let cursor = index;
  while (cursor < text.length) {
    if (text.startsWith('<!--', cursor)) {
      const end = text.indexOf('-->', cursor + 4);
      if (end < 0) throw new Malformed();
      cursor = end + 3;
    } else if (options.mustache && text.startsWith('{{', cursor)) {
      const end = text.indexOf('}}', cursor + 2);
      if (end < 0) throw new Malformed();
      cursor = end + 2;
    } else if (options.braces && text[cursor] === '{') {
      if (options.logicBlocks && text[cursor + 1] === '#') blocks++;
      else if (options.logicBlocks && text[cursor + 1] === '/') blocks = Math.max(0, blocks - 1);
      cursor = skipExpression(text, cursor);
    } else if (text.startsWith('</', cursor)) {
      const name = /^<\/([A-Za-z][\w:.-]*)\s*>/.exec(text.slice(cursor, cursor + 256));
      if (!name?.[1]) { cursor += 2; continue; }
      const closing = name[1].toLowerCase();
      cursor += name[0].length;
      const open = stack.lastIndexOf(closing);
      if (open >= 0) stack.length = open;
      if (options.stopAt !== undefined && stack.length === 0) return cursor;
    } else if (startsTag(text, cursor)) {
      const tag = tagAt(text, cursor, options.braces, options.logicBlocks === true);
      cursor = tag.end;
      if (tag.selfClosing || voidElements.has(tag.name)) continue;
      if (rawElements.has(tag.name)) {
        const content = rawContent(text, tag.end, tag.name);
        if (tag.name === 'script') options.onScript(tag, { start: tag.end, end: content.end }, stack.length + blocks);
        cursor = content.close;
      } else stack.push(tag.name);
    } else cursor++;
  }
  if (options.stopAt !== undefined) throw new Malformed();
  return cursor;
}

function scriptExtension(tag: Tag, kind: 'vue' | 'svelte' | 'astro'): Extension | undefined {
  if (tag.attributes.has('src')) return undefined;
  const type = tag.attributes.get('type')?.toLowerCase();
  if (type !== undefined && !scriptTypes.has(type)) return undefined;
  if (kind === 'astro') return tag.attributes.has('is:inline') ? '.js' : '.ts';
  const lang = (tag.attributes.get('lang') ?? (type?.endsWith('typescript') ? 'ts' : 'js')).toLowerCase();
  switch (lang) {
    case 'js': case 'javascript': return '.js';
    case 'ts': case 'typescript': return '.ts';
    case 'jsx': return kind === 'vue' ? '.jsx' : undefined;
    case 'tsx': return kind === 'vue' ? '.tsx' : undefined;
    default: return undefined;
  }
}

const extensionRank: Readonly<Record<Extension, number>> = { '.js': 0, '.jsx': 1, '.ts': 2, '.tsx': 3 };
function combined(blocks: readonly { readonly range: Range; readonly extension: Extension }[]): Group[] {
  if (!blocks.length) return [];
  const extension = blocks.map(block => block.extension).reduce((best, next) => extensionRank[next] > extensionRank[best] ? next : best);
  return [{ blocks: blocks.map(block => block.range), extension, markup: true }];
}

function vueGroups(text: string): Group[] {
  const blocks: { range: Range; extension: Extension }[] = [];
  let cursor = 0;
  while (cursor < text.length) {
    if (text.startsWith('<!--', cursor)) {
      const end = text.indexOf('-->', cursor + 4);
      if (end < 0) throw new Malformed();
      cursor = end + 3;
    } else if (startsTag(text, cursor)) {
      const tag = tagAt(text, cursor, false);
      if (tag.selfClosing) { cursor = tag.end; continue; }
      const lang = tag.attributes.get('lang')?.toLowerCase();
      if (tag.name === 'template' && (lang === undefined || lang === 'html')) {
        cursor = walkMarkup(text, tag.end, { braces: false, mustache: true, stopAt: 'template', onScript: () => undefined });
        continue;
      }
      // Every other top-level block (script, style, custom blocks, templates
      // in another language) is raw text up to its closing tag.
      const content = rawContent(text, tag.end, tag.name);
      const extension = tag.name === 'script' ? scriptExtension(tag, 'vue') : undefined;
      if (extension) blocks.push({ range: { start: tag.end, end: content.end }, extension });
      cursor = content.close;
    } else cursor++;
  }
  return combined(blocks);
}

function svelteGroups(text: string): Group[] {
  const blocks: { range: Range; extension: Extension }[] = [];
  walkMarkup(text, 0, { braces: true, mustache: false, logicBlocks: true, onScript: (tag, range, depth) => {
    const extension = depth === 0 ? scriptExtension(tag, 'svelte') : undefined;
    if (extension) blocks.push({ range, extension });
  } });
  return combined(blocks);
}

function astroGroups(text: string): Group[] {
  const groups: Group[] = [];
  let markup = 0;
  const fence = /^(\uFEFF?\s*)---[ \t]*(?:\r\n|\r|\n)/.exec(text);
  if (fence) {
    const start = fence[0].length;
    const close = /^---[ \t]*\r?$/m.exec(text.slice(start));
    if (!close) throw new Malformed();
    groups.push({ blocks: [{ start, end: start + close.index }], extension: '.ts', markup: true });
    markup = start + close.index + close[0].length;
  }
  walkMarkup(text, markup, { braces: true, mustache: false, onScript: (tag, range) => {
    const extension = scriptExtension(tag, 'astro');
    if (extension) groups.push({ blocks: [range], extension, markup: false });
  } });
  return groups;
}

/** The script groups of a component, or undefined when its structure cannot be read. */
export function componentScripts(file: string, text: string): readonly Group[] | undefined {
  const kind = /\.(vue|svelte|astro)$/i.exec(file)?.[1]?.toLowerCase();
  try {
    switch (kind) {
      case 'vue': return vueGroups(text);
      case 'svelte': return svelteGroups(text);
      case 'astro': return astroGroups(text);
      default: return undefined;
    }
  } catch (error) {
    if (error instanceof Malformed) return undefined;
    throw error;
  }
}

export function maskedText(text: string, blocks: readonly Range[]): string {
  let result = '';
  let cursor = 0;
  const blank = (end: number): void => { result += text.slice(cursor, end).replace(/[^\n\r\u2028\u2029]/gu, ' '); };
  for (const block of [...blocks].sort((a, b) => a.start - b.start)) {
    blank(block.start);
    result += text.slice(block.start, block.end);
    cursor = block.end;
  }
  blank(text.length);
  return result;
}

export function componentSources(component: string, text: string): readonly ComponentSource[] | undefined {
  const groups = componentScripts(component, text);
  if (groups === undefined) return undefined;
  const allBlocks = groups.flatMap(group => group.blocks);
  return groups.map((group, index) => ({ component, text, blocks: group.blocks, masked: maskedText(text, group.blocks),
    markup: group.markup, allBlocks, path: `${component}.daytona-upgrade${index ? `-${index}` : ''}${group.extension}` }));
}

/**
 * Moves the edits planned for a masked source into the component's script
 * blocks. An insertion in blanked text moves to the block on the same line; a
 * range is cut to the one block it overlaps. Undefined when an edit would
 * touch markup.
 */
export function componentEdits(source: ComponentSource, edits: readonly Edit[]): readonly Edit[] | undefined {
  const blocks = [...source.blocks].sort((a, b) => a.start - b.start);
  const sameLine = (start: number, end: number): boolean => !lineBreak.test(source.text.slice(start, end));
  const moved: Edit[] = [];
  for (const edit of edits) {
    if (edit.start === edit.end) {
      const inside = blocks.find(block => block.start <= edit.start && edit.start <= block.end);
      const next = blocks.find(block => block.start >= edit.start && sameLine(edit.start, block.start));
      const previous = [...blocks].reverse().find(block => block.end <= edit.start && sameLine(block.end, edit.start));
      const at = inside ? edit.start : next ? next.start : previous?.end;
      if (at === undefined) return undefined;
      // Indentation measured over the blanked tag is not the code's: drop it.
      moved.push({ ...edit, start: at, end: at, text: at === edit.start ? edit.text : edit.text.replace(/^[ \t]+/, '') });
      continue;
    }
    const overlapping = blocks.filter(block => block.start < edit.end && block.end > edit.start);
    const [block] = overlapping;
    if (overlapping.length > 1) return undefined;
    if (!block) {
      if (edit.text !== '') return undefined;
      continue;
    }
    moved.push({ ...edit, start: Math.max(edit.start, block.start), end: Math.min(edit.end, block.end) });
  }
  return moved;
}

/** The component text with the edits of all its sources, or undefined when they overlap. */
export function editedComponent(text: string, edits: readonly Edit[]): string | undefined {
  try { return applyEdits(text, edits); } catch (error) {
    if (error instanceof UpgradeError) return undefined;
    throw error;
  }
}

export class ComponentPaths {
  readonly #paths = new Map<string, string>();
  add(virtual: string, component: string): void { if (virtual !== component) this.#paths.set(virtual, component); }
  item(item: Item): Item {
    let message = item.message;
    for (const [virtual, component] of this.#paths) message = message.replaceAll(virtual, component);
    const file = this.#paths.get(item.file) ?? item.file;
    return file === item.file && message === item.message ? item : { ...item, file, message };
  }
  file(file: string): string { return this.#paths.get(file) ?? file; }
}

/** One access to a moved client member in component markup. */
export type MarkupAccess = {
  readonly offset: number;
  readonly member: string;
  /** The receiver when it is a plain name chain (`a`, `a.b`, `a?.b`); undefined for calls, indexing and other forms. */
  readonly receiver?: string;
  /** The first name of that chain. */
  readonly root?: string;
};

/**
 * Every access to one of members in a component's markup: the text outside
 * all its script blocks and `<style>` elements, as `.member`, `?.member` or
 * `['member']` after a name, `)` or `]`, unless the receiver ends in `.v0` /
 * `.v2`. Plain text that looks like such an access counts too.
 */
export function markupAccesses(text: string, scripts: readonly Range[], members: readonly string[]): readonly MarkupAccess[] {
  let markup = blankRanges(text, scripts);
  const styles = [...markup.matchAll(/<style\b[^>]*>[\s\S]*?<\/style\s*>/gi)].map(match => ({ start: match.index, end: match.index + match[0].length }));
  markup = blankRanges(markup, styles);
  const names = members.map(member => member.replace(/[$]/g, '\\$')).join('|');
  const accesses: MarkupAccess[] = [];
  const add = (offset: number, receiverEnd: number, member: string): void => {
    const before = markup.slice(Math.max(0, receiverEnd - 512), receiverEnd);
    const chain = /(?:[A-Za-z_$][\w$]*\s*(?:\?\.|\.)\s*)*[A-Za-z_$][\w$]*\s*$/.exec(before);
    const previous = chain ? before.slice(0, chain.index).trimEnd().at(-1) : before.trimEnd().at(-1);
    if (chain && previous !== '.') {
      const receiver = chain[0].replace(/\s+/g, '');
      const segments = receiver.split(/\??\./);
      if (segments.at(-1) === 'v0' || segments.at(-1) === 'v2') return;
      accesses.push({ offset: receiverEnd - chain[0].length, member, receiver, root: segments[0] ?? receiver });
    } else if (chain || previous === ')' || previous === ']') accesses.push({ offset, member });
  };
  for (const match of markup.matchAll(new RegExp(`(\\?\\.|\\.)(${names})(?![\\w$])`, 'g'))) {
    if (match[2] !== undefined) add(match.index, match.index, match[2]);
  }
  for (const match of markup.matchAll(new RegExp(`\\[\\s*(['"\`])(${names})\\1\\s*\\]`, 'g'))) {
    if (match[2] !== undefined) add(match.index, match.index, match[2]);
  }
  return accesses.sort((a, b) => a.offset - b.offset);
}

function blankRanges(text: string, ranges: readonly Range[]): string {
  let result = '';
  let cursor = 0;
  for (const range of [...ranges].sort((a, b) => a.start - b.start)) {
    result += text.slice(cursor, range.start) + text.slice(range.start, range.end).replace(/[^\n\r\u2028\u2029]/gu, ' ');
    cursor = range.end;
  }
  return result + text.slice(cursor);
}
