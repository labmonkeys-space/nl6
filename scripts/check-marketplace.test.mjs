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

// Every way an example can name a release is checked: a tag ref, a quoted
// input and a flow mapping.
const example = (...lines) => findings({ ...good, docs: { 'README.md': lines.join('\n') } });
assert.deepEqual(example('- uses: labmonkeys-space/nl6@v0.44.0', '  with: { version: "v0.44.0" }'), []);
assert.match(example('- uses: labmonkeys-space/nl6@v0.43.0')[0], /README\.md:1: .*v0\.43\.0/);
assert.match(example(readme, '', '- uses: https://github.com/labmonkeys-space/nl6@<SHA>  # v0.43.0')[0], /README\.md:5: /);
assert.match(example('- uses: labmonkeys-space/nl6@<SHA>  # v0.44.0', '  with:', '    version: "v0.43.0"')[0], /README\.md:3: /);
assert.match(example('- uses: labmonkeys-space/nl6@<SHA>  # v0.44.0', '  with: { version: v0.43.0 }')[0], /README\.md:2: /);

// An example that names no release cannot be held to the current one.
assert.match(example('- uses: labmonkeys-space/nl6@main')[0], /README\.md:1: .*names no release/);

// A version outside an example's step is not the action's: another step, a
// block after a blank line, and a container image that shares the name.
assert.deepEqual(
  example(
    readme,
    '- uses: actions/setup-go@<SHA>  # v7.1.0',
    '  with:',
    '    version: v1.2.3',
    '',
    'version: v1.2.3',
    'image: ghcr.io/labmonkeys-space/nl6@sha256:abc  # v0.40.0',
  ),
  [],
);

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
