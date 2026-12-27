/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 *
 * Node test for check-marketplace.mjs. Run with
 * `node scripts/check-marketplace.test.mjs` (or `make marketplace-check`).
 * No network and no repository files: every case passes its own text.
 */

import assert from 'node:assert/strict';
import { actionDescription, findings } from './check-marketplace.mjs';

const action = (description) => `name: Set up nl6-e2e\ndescription: ${description}\nruns:\n  using: composite\n`;
const readme = [
  '- uses: labmonkeys-space/nl6@<commit SHA>  # v0.44.0',
  '  with:',
  '    version: v0.44.0',
].join('\n');
const good = { action: action('Install nl6-e2e.'), version: '0.44.0', docs: { 'README.md': readme } };

// actionDescription: a plain, a quoted and a folded scalar read as one line.
assert.equal(actionDescription(action('Install nl6-e2e.')), 'Install nl6-e2e.');
assert.equal(actionDescription(action('"Install: nl6-e2e."')), 'Install: nl6-e2e.');
assert.equal(
  actionDescription('name: x\ndescription: >-\n  Install one release\n  of nl6-e2e.\n\ninputs:\n'),
  'Install one release of nl6-e2e.',
);
assert.equal(actionDescription('name: x\n'), '');

// The shipped shape passes.
assert.deepEqual(findings(good), []);

// No action.yml at the root: the Marketplace cannot list the repository.
assert.match(findings({ ...good, action: null })[0], /action\.yml is missing/);

// The description limit is 125 characters, and 125 itself is allowed.
assert.deepEqual(findings({ ...good, action: action('x'.repeat(125)) }), []);
assert.match(findings({ ...good, action: action('x'.repeat(126)) })[0], /126 characters/);
assert.match(findings({ ...good, action: 'name: x\n' })[0], /no description/);

// A stale version is named with its file and line, on both example lines.
const stale = findings({ ...good, version: '0.45.0' });
assert.equal(stale.length, 2);
assert.match(stale[0], /README\.md:1: .*v0\.44\.0.*v0\.45\.0/);
assert.match(stale[1], /README\.md:3: /);

// Other versions on the page are not action examples.
assert.deepEqual(
  findings({ ...good, docs: { 'README.md': `${readme}\n| YANG-Push | New in v0.40.0 |\n![x](shot-v0.9.0.png)` } }),
  [],
);

// A blockquote is a note about the past: its versions and its old path pass.
assert.deepEqual(
  findings({
    ...good,
    docs: { 'README.md': `${readme}\n> Moved in v0.43.0 from labmonkeys-space/nl6/.github/actions/setup-nl6-e2e@<SHA>  # v0.43.0` },
  }),
  [],
);

// The old path outside a blockquote advertises an action that is gone.
assert.match(
  findings({
    ...good,
    docs: { 'README.md': readme, 'docs/x.md': '- uses: labmonkeys-space/nl6/.github/actions/setup-nl6-e2e@<SHA>  # v0.44.0' },
  })[0],
  /docs\/x\.md:1: .*old path/,
);

// The README is the listing body, so it must show how to call the action.
assert.match(findings({ ...good, docs: { 'README.md': '# nl6\n' } })[0], /README\.md shows no/);

console.log('check-marketplace: all cases pass');
