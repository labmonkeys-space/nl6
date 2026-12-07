#!/usr/bin/env node
/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 *
 * check-csp.mjs — fail the docs build when a built page is missing its
 * Content-Security-Policy, or carries one that does not cover what the page
 * actually contains.
 *
 * The policy is injected by scripts/inject-csp.mjs after `docusaurus build`
 * exits. That script derives the inline-script hashes from the same HTML it
 * rewrites, so it cannot disagree with itself. This check therefore
 * re-derives them INDEPENDENTLY rather than importing the script's helper.
 * What it catches is the injection not running at all (a bare `docusaurus
 * build`, a dropped step in `npm run build`), a page it missed, and any
 * post-processing step that adds an inline script after injection.
 *
 * It also guards the site's privacy claim (src/pages/privacy.md: no
 * third-party tracking), which the policy alone does not: a policy that
 * names a third-party origin would let a page reach it, and a page that
 * references one would break under a policy that does not. So a directive
 * may name no host or scheme (the site's own origin is 'self'), except data:
 * in font-src and img-src, and may appear only once; no src, srcset, poster
 * or object data attribute, no href outside a, area, base and non-fetching
 * links, no fetching link and no style attribute may point off the site;
 * and none of the stylesheets a page loads may import, url() or image-set()
 * anything off the site. Numeric and common named character references in
 * attributes are decoded, stylesheets are read token by token as CSS Syntax
 * defines them, and URLs are parsed with the URL parser, so `&#x68;ttps:`,
 * `\68 ttps:`, `/\host`, a tab or `@import"…"` does not hide a host. An absolute URL on the
 * site's own origin is on the site. font-src must allow 'self', where the
 * fonts are served from, and data: when a stylesheet inlines a font. Not
 * covered, among others: a stylesheet imported by another one is not
 * followed, a URL built by a script is not seen, and a
 * <meta http-equiv=refresh> is a navigation, not a fetch. The policy itself
 * still blocks what the check misses, except what it does not govern
 * (preconnect and dns-prefetch hints, navigations).
 *
 * Run against build/ after `npm run build`:
 *   node scripts/check-csp.mjs [build-dir] [site-origin]
 * The site origin defaults to the `url` of docusaurus.config.ts.
 * scripts/check-csp.test.mjs runs it against fixture pages.
 */

import {createHash} from 'node:crypto';
import {readdirSync, readFileSync} from 'node:fs';
import path from 'node:path';
import {fileURLToPath} from 'node:url';

const OUT_DIR = process.argv[2] ?? 'build';

// The site's own origin: an absolute URL on it is on the site, as 'self' is
// in production. Read from the config the build used unless given.
function configOrigin() {
  const config = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'docusaurus.config.ts');
  const m = /^\s*url:\s*['"]([^'"]+)['"]/m.exec(readFileSync(config, 'utf8'));
  if (!m) {
    console.error(`check-csp: no url in ${config}; pass the site origin as the second argument`);
    process.exit(1);
  }
  return m[1];
}
const SITE_ORIGIN = new URL(process.argv[3] ?? configOrigin()).origin;

// Directives whose absence would make the policy pointless. Deliberately not a
// full comparison against the plugin's string: this asserts the security
// floor, not byte equality, so tightening the policy does not mean editing two
// files in lockstep.
const REQUIRED_DIRECTIVES = [
  'default-src',
  'base-uri',
  'object-src',
  'script-src',
  'style-src',
  'frame-src',
  'form-action',
];

// The content attribute must be double-quoted: every policy worth having
// contains keyword sources like 'self', so single quotes cannot delimit it.
// The lookahead keeps Content-Security-Policy-Report-Only from matching.
const CSP_META_RE =
  /<meta[^>]+http-equiv=["']?Content-Security-Policy(?=["'\s>])["']?[^>]*content="([^"]+)"/i;
// An end tag is `</` + name + anything up to `>`: the HTML parser accepts
// `</script >` and also `</script foo="bar">`, discarding the attributes
// (WHATWG §13.2.5.10). A regex that insists on `</script>` — or on `\s*>` —
// ends the match late and hashes the wrong bytes, which for a hash allowlist
// means the browser blocks the script. Requiring whitespace after the name
// keeps `</scriptfoo>` from matching, since that is not an end tag.
const SCRIPT_RE = /<script\b([^>]*)>([\s\S]*?)<\/script(?:\s[^>]*)?>/gi;
const TYPE_ATTR_RE = /\btype\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))/i;
const EXECUTABLE_SCRIPT_TYPES = new Set([
  '',
  'module',
  'text/javascript',
  'application/javascript',
  'text/ecmascript',
  'application/ecmascript',
  'text/jscript',
]);

// A source expression that is not an origin: a quoted keyword or hash
// ('self', 'none', 'unsafe-inline', 'sha256-…'). Anything else (a host,
// https:, *) lets the page reach elsewhere. data: fetches nothing, but a
// data: script or frame runs content no hash covers, so it is allowed only
// where it is harmless: fonts and images. blob: is used nowhere.
const KEYWORD_SOURCE_RE = /^'[^']+'$/;
const DATA_SOURCE_DIRECTIVES = new Set(['font-src', 'img-src']);
// Resolved against an origin no page can name, so any other host is off the
// site. data: and blob: carry their content and fetch nothing. Both schemes,
// because a scheme-relative form resolves differently under each:
// `https:\host` stays on an https page and leaves an http one.
const SITE_BASES = ['https://site.invalid/page/', 'http://site.invalid/page/'];
// A minified page leaves attribute values unquoted, so all three forms count.
// A quoted value may hold a `>`, which does not end the tag. A quote opens a
// value only right after the `=`: in `alt=a"b` it is an ordinary character.
const TAG_RE = /<([a-z][a-z0-9-]*)\b((?:[^>=]|=\s*(?:"[^"]*"|'[^']*')|=(?!\s*(?:"[^"]*"|'[^']*')))*)>/gi;
// Elements whose href is a navigation (or, for base, governed by base-uri);
// on any other element (SVG image and use, among others) it is a fetch.
const NAVIGATION_HREF_TAGS = new Set(['a', 'area', 'base', 'link']);
const ATTR_RE = /([^\s"'=<>/]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g;
// link rel values that name a document, not a resource the browser fetches.
const NON_FETCHING_RELS = new Set(['canonical', 'alternate']);
// The functions whose string arguments are URLs.
const CSS_URL_FUNCTIONS = new Set(['url', 'src', 'image-set', '-webkit-image-set']);
const QUOTE_AHEAD_RE = /\s*["']/y;
const INLINE_FONT_RE = /^\s*data:(?:font\/|application\/(?:x-)?font)/i;
const STYLE_BLOCK_RE = /<style\b[^>]*>([\s\S]*?)<\/style\s*>/gi;

const NAMED_REFS = {amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", tab: '\t', newline: '\n', colon: ':', sol: '/', bsol: '\\', period: '.', lpar: '(', rpar: ')', commat: '@', num: '#', quest: '?', semi: ';', percnt: '%'};
/**
 * The character a numeric reference or escape names. Zero, or a value past
 * U+10FFFF, is U+FFFD, as in a browser, rather than an error.
 */
function codePoint(n) {
  if (n === 0 || n > 0x10ffff) return '\ufffd';
  return String.fromCodePoint(n);
}

/** An attribute value as the browser sees it: character references decoded. */
function decodeAttr(value) {
  return value.replace(/&(?:#x([0-9a-f]+)|#([0-9]+)|([a-z]+));?/gi, (all, hex, dec, name) => {
    if (hex) return codePoint(parseInt(hex, 16));
    if (dec) return codePoint(parseInt(dec, 10));
    return NAMED_REFS[name.toLowerCase()] ?? all;
  });
}

function attributes(attrs) {
  const out = new Map();
  for (const m of attrs.matchAll(ATTR_RE)) {
    const name = m[1].toLowerCase();
    // The browser keeps the first of two attributes with the same name.
    if (!out.has(name)) out.set(name, decodeAttr(m[2] ?? m[3] ?? m[4] ?? ''));
  }
  return out;
}

/** The URL parsed against `base`, or null when it does not parse. */
function parse(url, base = SITE_BASES[0]) {
  try {
    return new URL(url, base);
  } catch {
    return null;
  }
}

/** True when fetching `url` from a page, served over http or https, would leave the site. */
function offSite(url) {
  return SITE_BASES.some((base) => {
    const u = parse(url, base);
    if (u === null) return true;
    if (u.protocol === 'data:' || u.protocol === 'blob:') return false;
    return u.host !== 'site.invalid' && u.origin !== SITE_ORIGIN;
  });
}

/**
 * The URLs a stylesheet imports or references with url(), src() or
 * image-set(). It reads the tokens of CSS Syntax Level 3, section 4, because
 * the same characters mean different things in different tokens: a slash and
 * a star open a comment, except in a string or an unquoted url(), and a quote
 * opens a string, except in an unquoted url(). A reader that gets one of
 * these wrong skips the rest of the stylesheet. A URL in an @namespace rule
 * names a namespace, and nothing fetches it.
 */
function cssReferences(source) {
  const css = source.replace(/\r\n?|\f/g, '\n').replace(/\0/g, '\ufffd');
  const refs = [];
  const functions = []; // the open parentheses, each with its function name
  let rule = null; // 'import' until its URL, 'namespace' until the rule ends
  let i = 0;

  const isName = (k) => k < css.length && /[-\w\u0080-\uffff]/.test(css[k]);
  const isEscape = (k) => css[k] === '\\' && k + 1 < css.length && css[k + 1] !== '\n';
  const startsName = (k) =>
    css[k] === '-' ? css[k + 1] === '-' || startsName(k + 1) : isEscape(k) || (isName(k) && !/\d/.test(css[k]));
  // Each of these starts at css[i] and leaves i after what it read.
  const escape = () => {
    const hex = /^[0-9a-f]{1,6}/i.exec(css.slice(i + 1, i + 7));
    if (!hex) {
      i += 2;
      return css[i - 1];
    }
    i += 1 + hex[0].length;
    if (/[ \t\n]/.test(css[i] ?? '')) i++;
    return codePoint(parseInt(hex[0], 16));
  };
  const name = () => {
    let out = '';
    while (isName(i) || isEscape(i)) out += isEscape(i) ? escape() : css[i++];
    return out.toLowerCase();
  };
  const string = () => {
    const quote = css[i++];
    let out = '';
    while (i < css.length && css[i] !== quote && css[i] !== '\n') {
      if (isEscape(i)) out += escape();
      else if (css[i] === '\\') i += 2; // an escaped newline is no character
      else out += css[i++];
    }
    if (css[i] === quote) i++;
    return out;
  };
  const unquotedUrl = () => {
    let out = '';
    while (i < css.length && css[i] !== ')') out += isEscape(i) ? escape() : css[i++];
    i++;
    return out.trim();
  };
  const found = (url) => {
    if (rule !== 'namespace') refs.push(url);
    if (rule === 'import') rule = null;
  };

  while (i < css.length) {
    const ch = css[i];
    if (ch === '/' && css[i + 1] === '*') {
      const end = css.indexOf('*/', i + 2);
      i = end === -1 ? css.length : end + 2;
    } else if (ch === '"' || ch === "'") {
      const value = string();
      if (rule === 'import' || CSS_URL_FUNCTIONS.has(functions.at(-1))) found(value);
    } else if (/\d/.test(ch)) {
      i++;
      name(); // a number and its unit: `1url(` is no url()
    } else if (ch === '#') {
      i++;
      name();
    } else if (ch === '@') {
      i++;
      const keyword = startsName(i) ? name() : '';
      if (keyword === 'import' || keyword === 'namespace') rule = keyword;
    } else if (startsName(i)) {
      const word = name();
      if (css[i] !== '(') continue;
      i++;
      QUOTE_AHEAD_RE.lastIndex = i;
      if (word === 'url' && !QUOTE_AHEAD_RE.test(css)) found(unquotedUrl());
      else functions.push(word);
    } else {
      if (ch === '(') functions.push('');
      else if (ch === ')') functions.pop();
      else if (ch === ';' || ch === '{' || ch === '}') rule = null;
      i++;
    }
  }
  return refs;
}

/**
 * Directive name → its source expressions, and the names that appear twice.
 * A browser enforces the first occurrence and ignores the others.
 */
function directives(policy) {
  const out = new Map();
  const duplicates = [];
  for (const part of policy.split(';')) {
    const [name, ...sources] = part.trim().split(/\s+/);
    if (!name) continue;
    const key = name.toLowerCase();
    if (out.has(key)) duplicates.push(key);
    else out.set(key, sources);
  }
  return {byName: out, duplicates};
}

const stylesheets = new Map();
function stylesheet(href) {
  const pathname = parse(href)?.pathname ?? href;
  let decoded = pathname;
  try {
    decoded = decodeURIComponent(pathname);
  } catch {
    // A malformed escape names no file; the caller reports it as missing.
  }
  const file = path.join(OUT_DIR, decoded);
  if (!stylesheets.has(file)) {
    let css = null;
    try {
      css = readFileSync(file, 'utf8');
    } catch {
      // Reported by the caller.
    }
    stylesheets.set(file, css);
  }
  return {file, css: stylesheets.get(file)};
}

const pages = readdirSync(OUT_DIR, {recursive: true})
  .filter((entry) => entry.endsWith('.html'))
  .map((entry) => path.join(OUT_DIR, entry));

if (pages.length === 0) {
  console.error(`check-csp: no HTML found under ${OUT_DIR}/ — did the build run?`);
  process.exit(1);
}

const failures = [];
// Every page loads the same stylesheet, so each text is read once.
const references = new Map();

for (const page of pages) {
  const html = readFileSync(page, 'utf8');
  const meta = CSP_META_RE.exec(html);
  if (!meta) {
    failures.push(`${page}: no Content-Security-Policy meta element`);
    continue;
  }
  const policy = meta[1];

  // A browser enforces every policy it finds, so a second one can block what
  // the first allows. Only the first is checked below, so count them here.
  const metas = html.match(new RegExp(CSP_META_RE.source, 'gi')).length;
  if (metas > 1) {
    failures.push(`${page}: ${metas} Content-Security-Policy meta elements, expected 1`);
  }

  for (const directive of REQUIRED_DIRECTIVES) {
    if (!new RegExp(`(^|;)\\s*${directive}\\s`, 'i').test(policy)) {
      failures.push(`${page}: policy is missing the ${directive} directive`);
    }
  }

  if (/script-src[^;]*'unsafe-inline'/i.test(policy)) {
    failures.push(`${page}: script-src allows 'unsafe-inline' — use hashes instead`);
  }

  const {byName: policyDirectives, duplicates} = directives(policy);
  for (const name of duplicates) {
    failures.push(`${page}: ${name} appears twice; a browser enforces only the first`);
  }
  for (const [name, sources] of policyDirectives) {
    for (const source of sources) {
      if (KEYWORD_SOURCE_RE.test(source)) continue;
      if (source.toLowerCase() === 'data:') {
        if (!DATA_SOURCE_DIRECTIVES.has(name)) {
          failures.push(`${page}: ${name} allows data:, which only font-src and img-src may`);
        }
        continue;
      }
      failures.push(`${page}: ${name} names an origin other than the site's own: ${source}`);
    }
  }

  // Every reference that leaves the site, and every stylesheet the page loads.
  const pageCss = [];
  for (const m of html.matchAll(TAG_RE)) {
    const tag = m[1].toLowerCase();
    const a = attributes(m[2]);
    const urls = [];
    if (a.has('src')) urls.push(a.get('src'));
    if (a.has('poster')) urls.push(a.get('poster'));
    if (tag === 'object' && a.has('data')) urls.push(a.get('data'));
    if (!NAVIGATION_HREF_TAGS.has(tag)) {
      for (const name of ['href', 'xlink:href']) if (a.has(name)) urls.push(a.get(name));
    }
    for (const name of ['srcset', 'imagesrcset']) {
      for (const candidate of (a.get(name) ?? '').split(',')) {
        const url = candidate.trim().split(/\s+/)[0];
        if (url) urls.push(url);
      }
    }
    const rels = (a.get('rel') ?? '').toLowerCase().split(/\s+/).filter(Boolean);
    const fetchingLink =
      tag === 'link' && a.has('href') && !(rels.length > 0 && rels.every((rel) => NON_FETCHING_RELS.has(rel)));
    if (fetchingLink) urls.push(a.get('href'));
    for (const url of urls) {
      if (offSite(url)) {
        failures.push(`${page}: <${tag}${rels.length ? ` rel=${rels.join(' ')}` : ''}> loads from off the site: ${url}`);
      }
    }
    if (fetchingLink && rels.includes('stylesheet') && !offSite(a.get('href'))) {
      const {file, css} = stylesheet(a.get('href'));
      if (css === null) {
        failures.push(`${page}: stylesheet ${a.get('href')} is not in the build (${file})`);
      } else {
        pageCss.push([a.get('href'), css]);
      }
    }
    if (a.has('style')) pageCss.push([`<${tag} style>`, a.get('style')]);
  }
  for (const m of html.matchAll(STYLE_BLOCK_RE)) pageCss.push(['<style>', m[1]]);
  let inlinesFont = false;
  for (const [where, css] of pageCss) {
    if (!references.has(css)) references.set(css, cssReferences(css));
    for (const ref of references.get(css)) {
      if (INLINE_FONT_RE.test(ref)) inlinesFont = true;
      if (offSite(ref)) {
        failures.push(`${page}: ${where} references a URL off the site: ${ref}`);
      }
    }
  }

  // The fonts are files of the site; Docusaurus inlines one under 10,000 bytes.
  const fontSources = policyDirectives.get('font-src');
  if (!fontSources) {
    failures.push(`${page}: policy has no font-src, so fonts fall back to default-src`);
  } else {
    if (!fontSources.includes("'self'")) {
      failures.push(`${page}: font-src does not allow 'self', where the site serves its fonts`);
    }
    if (inlinesFont && !fontSources.includes('data:')) {
      failures.push(`${page}: a stylesheet inlines a font as data:, which font-src does not allow`);
    }
  }

  // The meta only governs what the parser reaches after it. A page with no
  // script and no stylesheet has nothing to govern (search returns -1).
  const firstGoverned = html.search(/<script|<link[^>]+rel=["']?stylesheet/i);
  if (firstGoverned !== -1 && meta.index > firstGoverned) {
    failures.push(`${page}: CSP meta appears after a script or stylesheet it should govern`);
  }

  for (const match of html.matchAll(SCRIPT_RE)) {
    const attrs = match[1] ?? '';
    if (/\bsrc\s*=/i.test(attrs)) continue;
    const typeMatch = TYPE_ATTR_RE.exec(attrs);
    const type = (typeMatch?.[1] ?? typeMatch?.[2] ?? typeMatch?.[3] ?? '')
      .trim()
      .toLowerCase();
    if (!EXECUTABLE_SCRIPT_TYPES.has(type)) continue;
    const digest = createHash('sha256').update(match[2] ?? '', 'utf8').digest('base64');
    if (!policy.includes(`'sha256-${digest}'`)) {
      failures.push(
        `${page}: inline script not covered by script-src ` +
          `(expected 'sha256-${digest}'): ${(match[2] ?? '').trim().slice(0, 60)}…`,
      );
    }
  }
}

if (failures.length > 0) {
  console.error(`check-csp: ${failures.length} problem(s) in ${pages.length} page(s):`);
  for (const failure of failures) console.error(`  - ${failure}`);
  process.exit(1);
}

console.log(`check-csp: OK — ${pages.length} pages carry an enforceable CSP`);
