/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 *
 * Node test for check-csp.mjs. Run with `node scripts/check-csp.test.mjs`;
 * `make docs-test` runs it, and `make docs-build` runs that.
 *
 * A clean build only shows that the check is not too strict. Each case below
 * is a one-page build in a temporary directory, with the exit code and the
 * message check-csp must give: the reports it must make, the forms that must
 * not hide a host, and the references it must leave alone. Mutation-verify by
 * deleting one report from check-csp.mjs: the cases that expect it fail.
 *
 * The last part checks the font files: none may fall under the size below
 * which Docusaurus inlines a file into every page's CSS as a data: URL.
 */

import assert from 'node:assert/strict';
import {spawnSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {mkdirSync, mkdtempSync, readdirSync, rmSync, statSync, writeFileSync} from 'node:fs';
import {createRequire} from 'node:module';
import {tmpdir} from 'node:os';
import path from 'node:path';
import {fileURLToPath} from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const CHECK = path.join(HERE, 'check-csp.mjs');
const SITE = 'https://nl6.eu';

// The live policy's shape (scripts/inject-csp.mjs), without the script hashes.
const POLICY =
  "default-src 'self'; base-uri 'self'; object-src 'none'; frame-src 'none'; " +
  "form-action 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
  "font-src 'self'; img-src 'self' data:; connect-src 'self'";
const META = (policy) => `<meta http-equiv="Content-Security-Policy" content="${policy}">`;
const STYLESHEET = '<link rel="stylesheet" href="/assets/css/site.css">';

/** One page: the policy first, then the stylesheet, then the rest. */
function page({policy = POLICY, meta = META(policy), head = '', body = ''} = {}) {
  return `<!doctype html><html><head>${meta}${STYLESHEET}${head}</head><body>${body}</body></html>`;
}

const sha256 = (s) => createHash('sha256').update(s, 'utf8').digest('base64');
const SCRIPT = 'console.log(1)';
const swap = (from, to) => POLICY.replace(from, to);
const OFF = 'https://e.example/a.png';
const OFF_CSS = `references a URL off the site: ${OFF}`;

// [name, {html, css, files}, expected]: expected is 'ok' or a part of the
// message. css replaces the stylesheet; files adds paths under the build.
const CASES = [
  // The control, and what is allowed.
  ['clean page', {}, 'ok'],
  ['external <a href>', {html: page({body: '<a href="https://github.com/">x</a>'})}, 'ok'],
  ['external canonical link', {html: page({head: '<link rel=canonical href=https://example.org/>'})}, 'ok'],
  ['external alternate canonical link', {html: page({head: '<link rel="alternate canonical" href=https://example.org/>'})}, 'ok'],
  ['site-relative img and srcset', {html: page({body: '<img src=/img/a.svg srcset="/img/a.svg 2x">'})}, 'ok'],
  ['site-relative svg image href', {html: page({body: '<svg><image href="/img/a.png"/></svg>'})}, 'ok'],
  ['data: img', {html: page({body: '<img src="data:image/png;base64,AAAA">'})}, 'ok'],
  ['img on the site origin', {html: page({body: `<img src="${SITE}/img/a.png">`})}, 'ok'],
  ['first of two src wins', {html: page({body: '<img src="/a.png" src="https://e.example/b.png">'})}, 'ok'],
  ['script with src on the site, no hash', {html: page({head: '<script src="/assets/js/a.js"></script>'})}, 'ok'],
  ['JSON script, no hash', {html: page({head: `<script type="application/ld+json">{"a":1}</script>`})}, 'ok'],
  ['inline script with its hash', {html: page({policy: swap("script-src 'self'", `script-src 'self' 'sha256-${sha256(SCRIPT)}'`), body: `<script>${SCRIPT}</script>`})}, 'ok'],
  ['data: url() in CSS', {css: 'a{background:url(data:image/png;base64,AAAA)}'}, 'ok'],
  ['url() on the site origin in CSS', {css: `a{background:url(${SITE}/img/a.png)}`}, 'ok'],
  ['url() inside a CSS comment', {css: '/* a{background:url(https://e.example/a.png)} */a{color:red}'}, 'ok'],
  ['@namespace url()', {css: '@namespace svg url(http://www.w3.org/2000/svg);a{color:red}'}, 'ok'],
  ['a string after the URL of an @import', {css: `@import "/a.css" supports(content:"${OFF}");`}, 'ok'],
  ['a URL in a string that is no URL', {css: `a{content:"${OFF}"}`}, 'ok'],
  ['inlined font in a comment', {css: '/* url(data:font/woff2;base64,AAAA) */a{color:red}'}, 'ok'],
  ['surrogate and out-of-range escapes', {html: page({body: '<img alt="&#xd800;" src="/a.png">'}), css: 'a{content:"\\d800 \\110000 "}'}, 'ok'],
  ['external <area href>', {html: page({body: '<map><area href="https://github.com/"></map>'})}, 'ok'],
  ['inlined font, font-src allows data:', {html: page({policy: swap("font-src 'self'", "font-src 'self' data:")}), css: '@font-face{font-family:X;src:url(data:font/woff2;base64,AAAA)}'}, 'ok'],
  ['code point past U+10FFFF in an attribute', {html: page({body: '<img alt="&#x110000;" src="/a.png">'})}, 'ok'],

  // The policy.
  ['no HTML at all', {html: null}, 'no HTML found'],
  ['no policy', {html: page({meta: ''})}, 'no Content-Security-Policy meta element'],
  ['Report-Only policy is not a policy', {html: page({meta: META(POLICY).replace('Content-Security-Policy', 'Content-Security-Policy-Report-Only')})}, 'no Content-Security-Policy meta element'],
  ['two policies', {html: page({meta: META(POLICY) + META(POLICY)})}, '2 Content-Security-Policy meta elements'],
  ...['default-src', 'base-uri', 'object-src', 'script-src', 'style-src', 'frame-src', 'form-action'].map((d) => [
    `no ${d}`,
    {html: page({policy: POLICY.split('; ').filter((p) => !p.startsWith(`${d} `)).join('; ')})},
    `missing the ${d} directive`,
  ]),
  ["script-src 'unsafe-inline'", {html: page({policy: swap("script-src 'self'", "script-src 'self' 'unsafe-inline'")})}, "script-src allows 'unsafe-inline'"],
  ['font-src twice', {html: page({policy: swap("font-src 'self'", "font-src https://fonts.gstatic.com; font-src 'self'")})}, 'font-src appears twice'],
  ['host in style-src', {html: page({policy: swap("style-src 'self'", "style-src 'self' https://fonts.googleapis.com")})}, "style-src names an origin other than the site's own: https://fonts.googleapis.com"],
  ['https: in img-src', {html: page({policy: swap("img-src 'self' data:", "img-src 'self' https:")})}, "img-src names an origin other than the site's own: https:"],
  ['* in img-src', {html: page({policy: swap("img-src 'self' data:", "img-src 'self' *")})}, "img-src names an origin other than the site's own: *"],
  ['data: in script-src', {html: page({policy: swap("script-src 'self'", "script-src 'self' data:")})}, 'script-src allows data:, which only font-src and img-src may'],
  ['blob: in img-src', {html: page({policy: swap("img-src 'self' data:", "img-src 'self' data: blob:")})}, "img-src names an origin other than the site's own: blob:"],
  ['no font-src', {html: page({policy: swap("font-src 'self'; ", '')})}, 'policy has no font-src'],
  ["font-src without 'self'", {html: page({policy: swap("font-src 'self'", 'font-src data:')})}, "font-src does not allow 'self'"],
  ['inlined font, font-src without data:', {css: '@font-face{font-family:X;src:url(data:font/woff2;base64,AAAA)}'}, 'inlines a font as data:, which font-src does not allow'],
  ['policy after a script', {html: `<!doctype html><html><head><script src="/a.js"></script>${META(POLICY)}${STYLESHEET}</head></html>`}, 'CSP meta appears after a script or stylesheet'],
  ['inlined font as application/font-woff', {css: '@font-face{font-family:X;src:url("data:application/font-woff;base64,AAAA")}'}, 'inlines a font as data:, which font-src does not allow'],
  ['inline module script without its hash', {html: page({body: `<script type="module">${SCRIPT}</script>`})}, 'inline script not covered by script-src'],
  ['inline script without its hash', {html: page({body: `<script>${SCRIPT}</script>`})}, 'inline script not covered by script-src'],

  // References off the site, in the page.
  ['img', {html: page({body: '<img src=https://t.example/p.gif>'})}, '<img> loads from off the site: https://t.example/p.gif'],
  ['img after a quoted >', {html: page({body: '<img alt="a>b" src="//e.example/x">'})}, '<img> loads from off the site: //e.example/x'],
  ['second of two src does not hide the first', {html: page({body: '<img src="https://e.example/b.png" src="/a.png">'})}, '<img> loads from off the site'],
  ['img srcset', {html: page({body: '<img src=/a.png srcset="/a.png 1x, https://t.example/b.png 2x">'})}, '<img> loads from off the site: https://t.example/b.png'],
  ['link imagesrcset', {html: page({head: '<link rel=preload as=image href=/a.png imagesrcset="https://t.example/b.png 2x">'})}, 'loads from off the site: https://t.example/b.png'],
  ['video poster', {html: page({body: '<video poster="https://e.example/p.png"></video>'})}, '<video> loads from off the site'],
  ['object data', {html: page({body: '<object data="https://e.example/x.svg"></object>'})}, '<object> loads from off the site'],
  ['iframe', {html: page({body: '<iframe src=https://example.org/></iframe>'})}, '<iframe> loads from off the site'],
  ['svg image href', {html: page({body: '<svg><image href="https://e.example/x.png"/></svg>'})}, '<image> loads from off the site'],
  ['svg use xlink:href', {html: page({body: '<svg><use xlink:href="https://e.example/s.svg#a"/></svg>'})}, '<use> loads from off the site'],
  ['protocol-relative script', {html: page({head: '<script src=//cdn.example.org/x.js></script>'})}, '<script> loads from off the site'],
  ['stylesheet link', {html: page({head: '<link rel=stylesheet href="https://fonts.googleapis.com/css2?family=Inter">'})}, '<link rel=stylesheet> loads from off the site'],
  ['preconnect', {html: page({head: '<link rel=preconnect href=https://fonts.gstatic.com crossorigin>'})}, '<link rel=preconnect> loads from off the site'],
  ['icon next to alternate', {html: page({head: '<link rel="icon alternate" href=https://e.example/f.ico>'})}, '<link rel=icon alternate> loads from off the site'],
  ['&#x68;ttps', {html: page({head: '<link rel=preconnect href="&#x68;ttps://fonts.gstatic.com">'})}, 'loads from off the site: https://fonts.gstatic.com'],
  ['&colon;', {html: page({head: '<link rel=preconnect href="https&colon;//fonts.gstatic.com">'})}, 'loads from off the site: https://fonts.gstatic.com'],
  ['/\\host', {html: page({head: '<link rel=preconnect href="/\\fonts.gstatic.com">'})}, 'loads from off the site'],
  ['\\\\host', {html: page({head: '<link rel=preconnect href="\\\\fonts.gstatic.com">'})}, 'loads from off the site'],
  ['https:\\host', {html: page({head: '<link rel=preconnect href="https:\\fonts.gstatic.com">'})}, 'loads from off the site'],
  ['http:host', {html: page({head: '<link rel=preconnect href="http:fonts.gstatic.com">'})}, 'loads from off the site'],
  ['/&#9;/host', {html: page({head: '<link rel=dns-prefetch href="/&#9;/fonts.gstatic.com">'})}, 'loads from off the site'],
  ['/TAB/host', {html: page({head: '<link rel=dns-prefetch href="/\t/fonts.gstatic.com">'})}, 'loads from off the site'],
  ['URL that does not parse', {html: page({body: '<img src="http://[bad">'})}, '<img> loads from off the site: http://[bad'],
  ['link without rel', {html: page({head: `<link href="${OFF}">`})}, `<link> loads from off the site: ${OFF}`],
  ['quote inside an unquoted value', {html: page({body: `<img alt=a"b src=${OFF}>`})}, `<img> loads from off the site: ${OFF}`],
  ['another port of the site', {html: page({body: '<img src="https://nl6.eu:8443/a.png">'})}, '<img> loads from off the site'],
  ['the site as a user name', {html: page({body: '<img src="https://nl6.eu@e.example/a.png">'})}, '<img> loads from off the site'],
  ['style attribute with &lpar;', {html: page({body: `<div style="background:url&lpar;${OFF}&rpar;"></div>`})}, `<div style> ${OFF_CSS}`],
  ['style attribute url()', {html: page({body: '<div style="background:url(https://example.org/a.png)"></div>'})}, '<div style> references a URL off the site: https://example.org/a.png'],
  ['inline <style> url()', {html: page({head: '<style>body{background:url(https://example.org/a.png)}</style>'})}, '<style> references a URL off the site: https://example.org/a.png'],
  ['stylesheet not in the build', {html: page({head: '<link rel=stylesheet href="/assets/css/missing.css">'})}, 'stylesheet /assets/css/missing.css is not in the build'],
  ['stylesheet href with a malformed escape', {html: page({head: '<link rel=stylesheet href="/assets/css/a%zz.css">'})}, 'stylesheet /assets/css/a%zz.css is not in the build'],

  // References off the site, in a stylesheet.
  ['@import url()', {css: '@import url(https://fonts.googleapis.com/css2?family=Inter);'}, 'references a URL off the site: https://fonts.googleapis.com/css2?family=Inter'],
  ['@import "…"', {css: '@import "https://e.example/a.css";'}, 'references a URL off the site: https://e.example/a.css'],
  ['@import"…" (minified)', {css: 'a{color:red}@import"https://e.example/a.css";'}, 'references a URL off the site: https://e.example/a.css'],
  ['@import/**/"…"', {css: '@import/**/"https://e.example/a.css";'}, 'references a URL off the site: https://e.example/a.css'],
  ['url() double-quoted', {css: 'a{background:url("https://e.example/a.png")}'}, 'references a URL off the site: https://e.example/a.png'],
  ["url() single-quoted", {css: "a{background:url('https://e.example/a.png')}"}, 'references a URL off the site: https://e.example/a.png'],
  ['url() unquoted', {css: 'body{background:url(https://fonts.gstatic.com/x.woff2)}'}, 'references a URL off the site: https://fonts.gstatic.com/x.woff2'],
  ['escape \\3a', {css: 'body{background:url(https\\3a //e.example/x)}'}, 'references a URL off the site: https://e.example/x'],
  ['escape \\68', {css: 'body{background:url(\\68 ttps://e.example/x)}'}, 'references a URL off the site: https://e.example/x'],
  ['image-set string', {css: 'body{background:image-set("https://e.example/x.png" 1x)}'}, 'references a URL off the site: https://e.example/x.png'],
  ['-webkit-image-set string', {css: "body{background:-webkit-image-set('https://e.example/x.png' 1x)}"}, 'references a URL off the site: https://e.example/x.png'],
  ['"/*" in a string opens no comment', {css: 'a{content:"/*"}b{background:url(https://e.example/a.png)}c{content:"*/"}'}, 'references a URL off the site: https://e.example/a.png'],
  ['escaped /* opens no comment', {css: 'a{content:\\/*}b{background:url(https://e.example/a.png)}*/'}, 'references a URL off the site: https://e.example/a.png'],

  // A reader that mistakes one token for another skips what follows it.
  ['/* inside an unquoted url()', {css: 'b{background:url(https://e.example/*.png)}'}, 'references a URL off the site: https://e.example/*.png'],
  ['/* inside an earlier unquoted url()', {css: `a{background:url(/img/*.png)}b{background:url(${OFF})}/*! x */`}, OFF_CSS],
  ['quote inside an earlier unquoted url()', {css: `a{background:url(x'y)}c{content:'/*'}b{background:url(${OFF})}`}, OFF_CSS],
  ['escaped ) inside an earlier bad url()', {css: `a{background:url(x'\\))}b{background:url(${OFF})}`}, OFF_CSS],
  ['escaped CRLF in a string', {css: `a{content:"x\\\r\n/*"}b{background:url(${OFF})}`}, OFF_CSS],
  ['newline ends a string', {css: `a{content:"x\n}b{background:url(${OFF})}`}, OFF_CSS],
  ['form feed ends a string', {css: `a{content:"x\f}b{background:url(${OFF})}`}, OFF_CSS],
  ['url( inside a string', {css: `a{content:"url("}b{background:url(${OFF})}`}, OFF_CSS],
  ['url( after a number is no url()', {css: `a{b:1url(x")/*")}b{background:url(${OFF})}`}, OFF_CSS],
  ['url( after # is no url()', {css: `a{b:#url(x")/*")}b{background:url(${OFF})}`}, OFF_CSS],
  ['escape in a quoted url()', {css: 'b{background:url("\\68 ttps://e.example/a.png")}'}, OFF_CSS],
  ['escaped newline in a URL', {css: 'b{background:url("ht\\\ntps://e.example/a.png")}'}, OFF_CSS],
  ['escape in the name url', {css: `b{background:\\75rl(${OFF})}`}, OFF_CSS],
  ['url() with spaces', {css: `b{background:URL(  ${OFF}  )}`}, OFF_CSS],
  ['src()', {css: `b{background:src("${OFF}")}`}, OFF_CSS],
  ['@namespace in a string', {css: `a{content:"@namespace"}b{background:url(${OFF})}`}, OFF_CSS],
  ['@namespace with a block', {css: `@namespace{}b{background:url(${OFF})}`}, OFF_CSS],
  ['class named @namespace', {css: `.\\@namespace{color:red}b{background:url(${OFF})}`}, OFF_CSS],
  ['after an @namespace rule', {css: `@namespace "http://www.w3.org/2000/svg";b{background:url(${OFF})}`}, OFF_CSS],
  ['image-set string after a url()', {css: `b{background:image-set(url(/a.png) 1x, "${OFF}" 2x)}`}, OFF_CSS],
  ['image-set string after nested parentheses', {css: `b{background:image-set(url(/a.png) calc((1 + 1) * 1x), "${OFF}" 1x)}`}, OFF_CSS],
  ['image-set string after a type()', {css: `b{background:image-set("/a.avif" type("image/avif"), "${OFF}" type("image/png"))}`}, OFF_CSS],
];

let failed = 0;
for (const [name, {html = page(), css = 'body{color:#000}'}, expected] of CASES) {
  const dir = mkdtempSync(path.join(tmpdir(), 'check-csp-test-'));
  try {
    if (html !== null) {
      writeFileSync(path.join(dir, 'index.html'), html);
      mkdirSync(path.join(dir, 'assets', 'css'), {recursive: true});
      writeFileSync(path.join(dir, 'assets', 'css', 'site.css'), css);
    }
    const r = spawnSync(process.execPath, [CHECK, dir, SITE], {encoding: 'utf8'});
    const out = `${r.stdout}${r.stderr}`;
    const ok = expected === 'ok' ? r.status === 0 : r.status === 1 && out.includes(expected);
    if (!ok) {
      failed++;
      console.error(`FAIL ${name}: expected ${expected === 'ok' ? 'exit 0' : `exit 1 with "${expected}"`}, got exit ${r.status}:\n${out.trim()}`);
    }
  } finally {
    rmSync(dir, {recursive: true, force: true});
  }
}

// No font file may be small enough for Docusaurus to inline it: an inlined
// font is carried by every page's CSS whether the page uses it or not.
const require = createRequire(import.meta.url);
const {WEBPACK_URL_LOADER_LIMIT} = require('@docusaurus/utils');
const fontsDir = path.join(HERE, '..', 'src', 'fonts');
const fonts = readdirSync(fontsDir, {recursive: true}).filter((f) => f.endsWith('.woff2'));
assert.ok(fonts.length > 0, `no .woff2 under ${fontsDir}`);
for (const font of fonts) {
  const size = statSync(path.join(fontsDir, font)).size;
  if (size < Number(WEBPACK_URL_LOADER_LIMIT)) {
    failed++;
    console.error(`FAIL src/fonts/${font} is ${size} bytes, under the ${WEBPACK_URL_LOADER_LIMIT}-byte limit below which every page inlines it`);
  }
}

if (failed > 0) {
  console.error(`check-csp.test: ${failed} failure(s)`);
  process.exit(1);
}
console.log(`check-csp.test: OK (${CASES.length} cases, ${fonts.length} font files)`);
