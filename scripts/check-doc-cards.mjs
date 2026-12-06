#!/usr/bin/env node
/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 *
 * check-doc-cards.mjs — fail the docs build when a doc card shows one of
 * Docusaurus's fallback emoji instead of the site's stroke icon.
 *
 * src/theme/DocCard/Heading/Icon wraps upstream's icon and swaps the three
 * fallback emoji (🗃 category, 📄 page, 🔗 external link) for an inline SVG.
 * scripts/doc-card-icon.test.mjs tests the decision, iconKind; this checks
 * the wrapper's output in the built pages: every .theme-doc-card-icon holds
 * an <svg> and none of the three emoji. A wrapper that no longer swaps, or
 * swaps the wrong way, leaves the emoji in the HTML.
 *
 * Run against build/ after `npm run build`:
 *   node scripts/check-doc-cards.mjs [build-dir]
 */

import {readdirSync, readFileSync} from 'node:fs';
import path from 'node:path';

const OUT_DIR = process.argv[2] ?? 'build';
const FALLBACK_EMOJI = /[\u{1F5C3}\u{1F4C4}\u{1F517}]/u;
// The icon span of a card. Its content is an <svg> or an emoji, never a span.
const ICON_RE = /<span\s+class=(?:"([^"]*)"|'([^']*)'|([^\s>]+))[^>]*>([\s\S]*?)<\/span>/gi;

const pages = readdirSync(OUT_DIR, {recursive: true})
  .filter((entry) => entry.endsWith('.html'))
  .map((entry) => path.join(OUT_DIR, entry));

const failures = [];
let icons = 0;
const withCards = new Set();
for (const page of pages) {
  const html = readFileSync(page, 'utf8');
  for (const m of html.matchAll(ICON_RE)) {
    const classes = (m[1] ?? m[2] ?? m[3]).split(/\s+/);
    if (!classes.includes('theme-doc-card-icon')) continue;
    icons++;
    withCards.add(page);
    const content = m[4];
    if (FALLBACK_EMOJI.test(content)) {
      failures.push(`${page}: a doc card shows a fallback emoji: ${content.trim().slice(0, 20)}`);
    } else if (!/<svg\b/i.test(content)) {
      failures.push(`${page}: a doc card icon holds no <svg>: ${content.trim().slice(0, 40)}`);
    }
  }
}

// The category index pages carry cards. None found means the markup moved
// and this check sees nothing, which must not pass as a clean result.
if (icons === 0) {
  failures.push(`no .theme-doc-card-icon in ${pages.length} page(s) under ${OUT_DIR}/: did the DocCard markup change?`);
}

if (failures.length > 0) {
  console.error(`check-doc-cards: ${failures.length} problem(s):`);
  for (const failure of failures) console.error(`  - ${failure}`);
  process.exit(1);
}
console.log(`check-doc-cards: OK — ${icons} card icons on ${withCards.size} page(s) are stroke icons`);
