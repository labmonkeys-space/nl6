/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 *
 * Node test for iconKind (src/theme/DocCard/Heading/Icon/iconKind.ts), which
 * decides whether a doc card shows a stroke icon or the emoji it was given.
 * Run with `node scripts/doc-card-icon.test.mjs`; `make docs-build` runs it.
 * Node 22.18 and later strip the types of the imported .ts file.
 *
 * The upgrade risk is upstream: DocCard picks a fallback emoji per item, and
 * if Docusaurus changes one, iconKind no longer recognises it and the cards
 * show the emoji again with a green build. So the second part reads the
 * fallback emoji from the installed @docusaurus/theme-classic.
 * Mutation-verify by dropping the U+FE0F strip or changing a case in
 * iconKind: the matching assertions below fail.
 */

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { iconKind } from '../src/theme/DocCard/Heading/Icon/iconKind.ts';

// The three emoji, with and without the variation selector U+FE0F.
for (const [emoji, kind] of [
  ['🗃', 'folder'],
  ['📄', 'page'],
  ['🔗', 'external'],
]) {
  assert.equal(iconKind(emoji), kind, `${emoji}`);
  assert.equal(iconKind(`${emoji}\uFE0F`), kind, `${emoji} with U+FE0F`);
}

// Anything else is shown as given.
assert.equal(iconKind('⚙️'), null);
assert.equal(iconKind('🗃🗃'), null);
assert.equal(iconKind(''), null);
assert.equal(iconKind(undefined), null);
assert.equal(iconKind({ type: 'svg' }), null);

// Every fallback emoji of the installed DocCard maps to a stroke icon.
const require = createRequire(import.meta.url);
const docCard = readFileSync(
  require.resolve('@docusaurus/theme-classic/lib/theme/DocCard/index.js'),
  'utf8',
);
const fallback = /function getFallbackEmojiIcon\([^)]*\)\s*\{([\s\S]*?)\n\}/.exec(docCard);
assert.ok(fallback, 'getFallbackEmojiIcon not found in @docusaurus/theme-classic DocCard');
// The string literals of the function that hold an emoji ('category' is the
// item type it compares against).
const emoji = [...fallback[1].matchAll(/'([^']*)'/g)]
  .map((m) => m[1])
  .filter((s) => /\p{Extended_Pictographic}/u.test(s));
assert.equal(emoji.length, 3, `expected 3 fallback emoji, found ${JSON.stringify(emoji)}`);
for (const e of emoji) {
  assert.notEqual(iconKind(e), null, `upstream fallback ${JSON.stringify(e)} maps to no icon`);
}
assert.deepEqual(new Set(emoji.map(iconKind)), new Set(['folder', 'page', 'external']));

console.log(`doc-card-icon: OK (upstream fallback emoji: ${emoji.join(' ')})`);
