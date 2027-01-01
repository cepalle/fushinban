// SPDX-License-Identifier: AGPL-3.0-or-later

import ts from 'typescript';
import { describe, expect, it } from 'vitest';
import { fr } from './fr';

const SOURCES = import.meta.glob<string>(
  ['../**/*.{ts,tsx}', '!../**/*.test.{ts,tsx}', '!../**/*.generated.ts', '!../**/*.d.ts'],
  { query: '?raw', import: 'default', eager: true },
);

/** Messages a first argument of `t`, `msg` or `phrase` may be: a literal, or a choice between literals. */
function literalsOf(node: ts.Expression): string[] {
  if (ts.isStringLiteralLike(node)) return [node.text];
  if (ts.isParenthesizedExpression(node)) return literalsOf(node.expression);
  if (ts.isConditionalExpression(node)) {
    return [...literalsOf(node.whenTrue), ...literalsOf(node.whenFalse)];
  }
  if (ts.isBinaryExpression(node)) return [...literalsOf(node.left), ...literalsOf(node.right)];
  return [];
}

/** Shown as they are in every language: names, keys and syntax. */
const VERBATIM = /^(Fushinban|SNMPv2c|Tab|Esc|Ctrl\+K( \/ \/)?|\[\d+\] ADD_HOST_COMMENT;.*)$/;

const used = new Map<string, string>();
const untranslated: string[] = [];

for (const [path, text] of Object.entries(SOURCES)) {
  const file = path.replace(/^(\.\.\/)+/, '');
  const source = ts.createSourceFile(
    path,
    text,
    ts.ScriptTarget.Latest,
    true,
    path.endsWith('x') ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
  );
  const where = (node: ts.Node) =>
    `${file}:${source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1}`;
  const visit = (node: ts.Node): void => {
    if (ts.isCallExpression(node) && ts.isIdentifier(node.expression)) {
      const [message] = node.arguments;
      if (message && /^(t|msg|phrase)$/.test(node.expression.text)) {
        for (const literal of literalsOf(message)) used.set(literal, where(node));
      }
    }
    // A capital then a small letter: a sentence or a title, not a unit, a state or `key=`.
    if (
      ts.isJsxText(node) &&
      /[A-Z][a-z]/.test(node.text) &&
      !VERBATIM.test(node.text.trim())
    ) {
      untranslated.push(`${where(node)} ${node.text.trim()}`);
    }
    if (
      ts.isJsxAttribute(node) &&
      node.initializer &&
      ts.isStringLiteral(node.initializer) &&
      /^(title|placeholder|label|aria-label|alt|data-label)$/.test(node.name.getText(source)) &&
      /[A-Z][a-z]/.test(node.initializer.text) &&
      !VERBATIM.test(node.initializer.text)
    ) {
      untranslated.push(`${where(node)} ${node.initializer.text}`);
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
}

const placeholders = (message: string) => (message.match(/\{\w+\}/g) ?? []).sort();

describe('French catalog', () => {
  it('holds no message the console no longer uses', () => {
    expect(Object.keys(fr).filter((message) => !used.has(message))).toEqual([]);
  });

  it('keeps the values of each message', () => {
    for (const [message, translation] of Object.entries(fr)) {
      expect(placeholders(translation), message).toEqual(placeholders(message));
    }
  });
});

describe('Sources', () => {
  it('pass the text they show through t()', () => {
    expect(untranslated).toEqual([]);
  });
});
