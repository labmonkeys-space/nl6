#!/usr/bin/env node
/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 *
 * check-node-version.mjs — fail with a clear message when the running Node is
 * older than package.json "engines". `make docs-test` imports a .ts file,
 * which plain node can load from 22.18 on; an older 22.x otherwise stops with
 * ERR_UNKNOWN_FILE_EXTENSION. .nvmrc stays at the major version, because CI
 * takes its Node from it.
 */

import {readFileSync} from 'node:fs';

const {engines} = JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8'));
const want = /(\d+)\.(\d+)\.(\d+)/.exec(engines.node).slice(1).map(Number);
const have = process.versions.node.split('.').map(Number);
const i = want.findIndex((n, k) => n !== have[k]);
if (i !== -1 && have[i] < want[i]) {
  console.error(
    `Error: Node ${process.versions.node} is older than package.json engines (${engines.node}).\n` +
      "       Run 'nvm install 22 && nvm use 22' for the current 22.x.",
  );
  process.exit(1);
}
