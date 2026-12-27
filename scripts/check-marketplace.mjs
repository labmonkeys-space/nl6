/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 *
 * Fails when the repository would break its GitHub Marketplace listing.
 * Run with `node scripts/check-marketplace.mjs` (or `make marketplace-check`).
 *
 * The Marketplace lists the action.yml at the repository root, rejects a
 * description over 125 characters when a release is published, and shows the
 * README as the listing. Nothing on GitHub's side checks these before the
 * publish, and nothing keeps the usage examples on the current release, so a
 * listing would go on advertising a superseded version.
 *
 * The version of record is deploy/ansible/galaxy.yml, which
 * `make check-ansible-version` holds in step with the release tag.
 */

import { existsSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const DESCRIPTION_LIMIT = 125;
const ACTION_REPO = 'labmonkeys-space/nl6';
// A step that calls the action. The group is its ref and the rest of the line.
const USES = new RegExp(`uses:\\s*(?:https://github\\.com/)?${ACTION_REPO}@(.*)`);
const OLD_PATH = '.github/actions/setup-nl6-e2e@';
// The pages that show how to call the action. README.md is the listing body.
const PAGES = ['README.md', 'docs/reference/e2e-runner.md'];

/** The description of an action.yml as one line; '' when it has none. */
export function actionDescription(yaml) {
  const lines = yaml.split('\n');
  const at = lines.findIndex((line) => line.startsWith('description:'));
  if (at < 0) return '';
  const inline = lines[at].slice('description:'.length).trim();
  if (!/^[>|][+-]?$/.test(inline)) return inline.replace(/^(["'])(.*)\1$/, '$2');
  const block = [];
  for (const line of lines.slice(at + 1)) {
    if (line.trim() !== '' && !/^\s/.test(line)) break;
    block.push(line.trim());
  }
  return block.join(' ').trim();
}

/**
 * What would break the listing, one line per defect; empty when nothing would.
 * action is the text of the root action.yml (null when the file is missing),
 * version the release version without its "v", and docs the text of each page
 * by path. A blockquote line is a note about the past and is never checked.
 *
 * An example is a `uses:` line and the lines of its step, up to a blank line,
 * a code fence or the next step. Its `uses:` line must name the release, as
 * the ref or in a trailing comment, and so must a `version:` input in the
 * step. A `version:` anywhere else on a page is not the action's.
 */
export function findings({ action, version, docs }) {
  const found = [];
  if (action === null) {
    found.push('action.yml is missing at the repository root: the Marketplace lists no other place');
  } else {
    const description = actionDescription(action);
    if (description === '') {
      found.push('action.yml has no description');
    } else if (description.length > DESCRIPTION_LIMIT) {
      found.push(`action.yml: the description is ${description.length} characters, the Marketplace allows ${DESCRIPTION_LIMIT}`);
    }
  }

  for (const [path, text] of Object.entries(docs)) {
    const lines = text.split('\n').map((line, i) => ({ line, at: `${path}:${i + 1}` }));
    const checked = lines.filter(({ line }) => !line.trimStart().startsWith('>'));
    let inExample = false;
    for (const { line, at } of checked) {
      if (line.includes(OLD_PATH)) {
        found.push(`${at}: names the action at its old path, ${OLD_PATH.slice(0, -1)}`);
        continue;
      }
      const uses = line.match(USES);
      let shown = [];
      if (uses) {
        inExample = true;
        shown = [...uses[1].matchAll(/\bv(\d+\.\d+\.\d+)/g)];
        if (shown.length === 0) {
          found.push(`${at}: the example names no release, pin a commit and add "# v${version}"`);
        }
      } else if (line.trim() === '' || /^\s*(```|- )/.test(line)) {
        inExample = false;
      } else if (inExample) {
        shown = [...line.matchAll(/\bversion:\s*["']?v?(\d+\.\d+\.\d+)/g)];
      }
      for (const [, release] of shown) {
        if (release !== version) {
          found.push(`${at}: the example shows v${release}, the release is v${version}`);
        }
      }
    }
    if (path === 'README.md' && !checked.some(({ line }) => USES.test(line))) {
      found.push(`README.md shows no "uses: ${ACTION_REPO}@..." example, and it is the listing body`);
    }
  }
  return found;
}

function main() {
  const root = join(dirname(fileURLToPath(import.meta.url)), '..');
  const read = (path) => readFileSync(join(root, path), 'utf8');
  const version = read('deploy/ansible/galaxy.yml').match(/^version:\s*(\S+)/m)[1];
  const found = findings({
    action: existsSync(join(root, 'action.yml')) ? read('action.yml') : null,
    version,
    docs: Object.fromEntries(PAGES.map((path) => [path, read(path)])),
  });
  if (found.length > 0) {
    console.error(found.map((line) => `marketplace-check: ${line}`).join('\n'));
    process.exit(1);
  }
  console.log(`marketplace-check: action.yml and the examples in ${PAGES.join(' and ')} match v${version}`);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) main();
