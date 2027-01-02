/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 *
 * Node test for check-headers.mjs. Run with `node scripts/check-headers.test.mjs`
 * (or `make check-headers`, which runs it before the check itself).
 *
 * Each allowed form is accepted, and each near miss is refused, so a check that
 * stopped requiring one of the two lines fails here.
 */

import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { copyFileSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { headerProblem, inScope } from './check-headers.mjs';

const collective = '/*\n * Copyright The nl6 Authors\n * SPDX-License-Identifier: Apache-2.0\n */\n\npackage main\n';
const forkedHeaderless =
  '#!/bin/sh\n# Copyright 2025 Sharon Aicler <saichler@gmail.com>\n# Copyright The nl6 Authors\n# SPDX-License-Identifier: Apache-2.0\n\necho hi\n';
const upstreamBoilerplate =
  '/*\n * © 2025 Sharon Aicler (saichler@gmail.com)\n *\n * Layer 8 Ecosystem is licensed under the Apache License, Version 2.0.\n' +
  ' * You may obtain a copy of the License at:\n */\n\npackage main\n';
const upstreamCopyrightWord = upstreamBoilerplate.replace('© 2025', 'Copyright 2025');
const afterDoctype = '<!DOCTYPE html>\n<!--\n  Copyright The nl6 Authors\n  SPDX-License-Identifier: Apache-2.0\n-->\n<html>\n';

// The allowed forms.
assert.equal(headerProblem(collective), null);
assert.equal(headerProblem(forkedHeaderless), null);
assert.equal(headerProblem(upstreamBoilerplate), null);
assert.equal(headerProblem(upstreamCopyrightWord), null);
assert.equal(headerProblem(afterDoctype), null);

// Near misses: each names what is missing.
assert.match(headerProblem('package main\n'), /no copyright/);
// The old one-person form, split so `git grep` for it finds no file.
const onePerson = 'Copyright 2026 ' + 'Ronny Trommer <ronny@no42.org>';
assert.match(headerProblem(`/*\n * ${onePerson}\n * SPDX-License-Identifier: Apache-2.0\n */\n`), /no copyright/);
assert.match(headerProblem('/*\n * Copyright The nl6 Authors\n */\n'), /no SPDX-License-Identifier: Apache-2.0/);
assert.match(headerProblem('/*\n * Copyright The nl6 Authors\n * SPDX-License-Identifier: MIT\n */\n'), /no SPDX-License-Identifier: Apache-2.0/);
assert.match(headerProblem('/*\n * © 2025 Sharon Aicler (saichler@gmail.com)\n */\n'), /no SPDX-License-Identifier: Apache-2.0/);

// The header must sit at the top: one below line 25 does not count.
assert.match(headerProblem('x\n'.repeat(30) + collective), /no copyright/);

// Scope: source files in, data and vendored code out.
for (const p of ['go/nl6/device.go', 'go/nl6/web/app_api.js', 'scripts/check-csp.mjs', 'sidebars.ts',
  'src/pages/index.tsx', 'src/css/mermaid.css', 'go/nl6/web/index.html', 'go/nl6/start.sh',
  'deploy/packages/x.py', 'flake.nix', 'Dockerfile', 'examples/netcalyx/Dockerfile', 'Makefile']) {
  assert.equal(inScope(p), true, p);
}
for (const p of ['go/nl6/web/libs/sigma.min.js', '.claude/skills/ci-standard/scripts/audit.sh',
  'go/nl6/resources/asr9k/asr9k_snmp.json', 'README.md',
  'go.mod', 'examples/x/config.yaml', 'assets/nl6-logo.svg', 'go/nl6/testdata/x.tsv']) {
  assert.equal(inScope(p), false, p);
}

// The script itself: in a repository holding one file without a header it exits 1
// and names the file. The script runs from a path with a space, so it must still
// recognise itself as the entry point.
const dir = mkdtempSync(join(tmpdir(), 'check headers '));
try {
  copyFileSync(fileURLToPath(new URL('./check-headers.mjs', import.meta.url)), join(dir, 'check-headers.mjs'));
  execFileSync('git', ['init', '-q'], { cwd: dir });
  writeFileSync(join(dir, 'bad.go'), 'package main\n');
  execFileSync('git', ['add', 'bad.go'], { cwd: dir });
  const run = spawnSync(process.execPath, [join(dir, 'check-headers.mjs')], { cwd: dir, encoding: 'utf8' });
  assert.equal(run.status, 1, run.stdout + run.stderr);
  assert.match(run.stderr, /bad\.go: no copyright/);
} finally {
  rmSync(dir, { recursive: true, force: true });
}

console.log('check-headers.test.mjs: ok');
