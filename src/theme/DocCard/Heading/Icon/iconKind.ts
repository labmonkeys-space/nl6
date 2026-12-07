/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

// Which stroke icon a doc card shows in place of its emoji. Kept apart from
// the component, with no import, so scripts/doc-card-icon.test.mjs can run it
// under plain node.

export type IconKind = 'folder' | 'page' | 'external';

// The fallback emoji of upstream DocCard (getFallbackEmojiIcon): 🗃 for a
// category, 📄 for a page, 🔗 for an external link. An author may start a
// label with one of them too. Either may carry a variation selector (📄️ is
// U+1F4C4 U+FE0F), so it is dropped before the comparison. Any other icon
// gets null and is shown as given.
export function iconKind(icon: unknown): IconKind | null {
  if (typeof icon !== 'string') {
    return null;
  }
  switch (icon.replace(/\uFE0F/g, '')) {
    case '🗃':
      return 'folder';
    case '📄':
      return 'page';
    case '🔗':
      return 'external';
    default:
      return null;
  }
}
