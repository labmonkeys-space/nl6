#!/usr/bin/env node
/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 *
 * check-headers.mjs: fail when a tracked source file lacks an allowed copyright
 * and license header. Run by `make check-headers`, which `make test` runs.
 *
 * Two forms are allowed, both within the first HEADER_LINES lines:
 *
 *   - `Copyright The nl6 Authors` and `SPDX-License-Identifier: Apache-2.0`.
 *     A forked file that came without a header also carries upstream's holder
 *     above them; the check does not ask for it, the rule in CLAUDE.md does.
 *   - Upstream's own Apache 2.0 boilerplate naming Sharon Aicler, which a forked
 *     file keeps verbatim. Upstream spells the notice with "©" in some files and
 *     "Copyright" in others; both are accepted.
 *
 * The holder is collective, as Kubernetes writes `Copyright The Kubernetes
 * Authors.`: who the authors are is the git history, under the DCO. A file whose
 * only holder is one person fails, so the old form cannot come back.
 *
 * Exits 1 and names every failing file. The pure parts are exported for
 * check-headers.test.mjs.
 */

import { execFileSync } from 'node:child_process';
import { existsSync, readFileSync, realpathSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

// A header below this line does not count: it sits under code a reader sees first.
const HEADER_LINES = 25;

const SOURCE_EXTENSIONS = /\.(go|js|mjs|ts|tsx|css|html|sh|py|nix)$/;
const SOURCE_BASENAMES = new Set(['Dockerfile', 'Makefile']);
// Vendored code keeps its own license and header: the third-party web libraries
// (go/nl6/web/libs/README.md) and the shared skills, copied verbatim from their
// own repository.
const EXCLUDED_PREFIXES = ['go/nl6/web/libs/', '.claude/skills/'];

const COLLECTIVE = /\bCopyright The nl6 Authors\b/;
const SPDX = /\bSPDX-License-Identifier: Apache-2\.0\b/;
const UPSTREAM_HOLDER = /(?:©|Copyright) 2025 Sharon Aicler \(saichler@gmail\.com\)/;
const UPSTREAM_LICENSE = /licensed under the Apache License, Version 2\.0/;

/** inScope reports whether path, relative to the repository root, is a source file the check covers. */
export function inScope(path) {
  if (EXCLUDED_PREFIXES.some((p) => path.startsWith(p))) return false;
  const base = path.slice(path.lastIndexOf('/') + 1);
  return SOURCE_BASENAMES.has(base) || SOURCE_EXTENSIONS.test(base);
}

/** headerProblem returns null when text opens with an allowed header, else what is missing. */
export function headerProblem(text) {
  const head = text.split('\n', HEADER_LINES).join('\n');
  if (UPSTREAM_HOLDER.test(head)) {
    return UPSTREAM_LICENSE.test(head) ? null : 'no SPDX-License-Identifier: Apache-2.0 or upstream license text';
  }
  if (!COLLECTIVE.test(head)) return 'no copyright line "Copyright The nl6 Authors"';
  if (!SPDX.test(head)) return 'no SPDX-License-Identifier: Apache-2.0';
  return null;
}

function main() {
  // Untracked files count too, so a new file fails on the first local run, not
  // first in CI. A tracked file deleted from disk is not there to check.
  let listing;
  try {
    listing = execFileSync('git', ['ls-files', '-z', '--cached', '--others', '--exclude-standard'], {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    });
  } catch {
    // A source tarball has no .git. Skip, so the rest of `make test` still runs there.
    console.log('check-headers: not a git work tree, skipped');
    return;
  }
  const files = [...new Set(listing.split('\0').filter(Boolean))].filter((f) => existsSync(f));
  const failures = [];
  for (const f of files.filter(inScope)) {
    const problem = headerProblem(readFileSync(f, 'utf8'));
    if (problem) failures.push(`  ${f}: ${problem}`);
  }
  if (failures.length > 0) {
    console.error(`check-headers: ${failures.length} source file(s) lack an allowed header:`);
    console.error(failures.join('\n'));
    console.error('See "Source file headers" in CLAUDE.md for the forms.');
    process.exit(1);
  }
  console.log(`check-headers: every source file carries an allowed header`);
}

// Compare real paths: a URL percent-encodes a space, and argv[1] may run through a symlink.
if (fileURLToPath(import.meta.url) === realpathSync(process.argv[1])) main();
