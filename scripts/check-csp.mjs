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
 * may name no host or scheme other than data: and blob: (the site's own
 * origin is 'self'), and may appear only once; no src, srcset, poster or
 * object data attribute, no href outside a, area, base and non-fetching
 * links, no fetching link and no style attribute may point off the site;
 * and none of the stylesheets a page loads may import, url() or image-set()
 * anything off the site. Character references in attributes and escapes in
 * CSS are decoded, and URLs are parsed with the URL parser, so `&#x68;ttps:`,
 * `\68 ttps:`, `/\host` or a tab does not hide a host. font-src must allow
 * 'self', where the fonts are served from, and data: when a stylesheet
 * inlines a font. Not covered, among others: a stylesheet imported by
 * another one is not followed, a URL built by a script is not seen, and a
 * <meta http-equiv=refresh> is a navigation, not a fetch. The policy itself
 * still blocks what the check misses, except what it does not govern
 * (preconnect and dns-prefetch hints, navigations).
 *
 * Run against build/ after `npm run build`.
 */

import {createHash} from 'node:crypto';
import {readdirSync, readFileSync} from 'node:fs';
import path from 'node:path';

const OUT_DIR = process.argv[2] ?? 'build';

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
// ('self', 'none', 'unsafe-inline', 'sha256-…') or the data: and blob:
// schemes. Anything else (a host, https:, *) lets the page reach elsewhere.
const NON_ORIGIN_SOURCE_RE = /^(?:'[^']+'|data:|blob:)$/i;
// Resolved against an origin no page can name, so any other host is off the
// site. data: and blob: carry their content and fetch nothing. Both schemes,
// because a scheme-relative form resolves differently under each:
// `https:\host` stays on an https page and leaves an http one.
const SITE_BASES = ['https://site.invalid/page/', 'http://site.invalid/page/'];
// A minified page leaves attribute values unquoted, so all three forms count.
// A quoted value may hold a `>`, which does not end the tag.
const TAG_RE = /<([a-z][a-z0-9-]*)\b((?:[^>"']|"[^"]*"|'[^']*')*)>/gi;
// Elements whose href is a navigation (or, for base, governed by base-uri);
// on any other element (SVG image and use, among others) it is a fetch.
const NAVIGATION_HREF_TAGS = new Set(['a', 'area', 'base', 'link']);
const ATTR_RE = /([^\s"'=<>/]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+)))?/g;
// link rel values that name a document, not a resource the browser fetches.
const NON_FETCHING_RELS = new Set(['canonical', 'alternate']);
const CSS_URL_RE = /url\(\s*(?:"([^"]*)"|'([^']*)'|([^)]*?))\s*\)/gi;
const CSS_IMPORT_RE = /@import\s+(?:url\(\s*)?["']?([^"')\s;]+)/gi;
// image-set() takes plain strings as well as url().
const CSS_IMAGE_SET_RE = /image-set\(([^)]*)\)/gi;
const CSS_STRING_RE = /"([^"]*)"|'([^']*)'/g;
const INLINE_FONT_RE = /url\(\s*["']?data:(?:font\/|application\/(?:x-)?font)/i;
const STYLE_BLOCK_RE = /<style\b[^>]*>([\s\S]*?)<\/style\s*>/gi;

const NAMED_REFS = {amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", tab: '\t', newline: '\n', colon: ':', sol: '/', bsol: '\\', period: '.'};
/** An attribute value as the browser sees it: character references decoded. */
function decodeAttr(value) {
  return value.replace(/&(?:#x([0-9a-f]+)|#([0-9]+)|([a-z]+));?/gi, (all, hex, dec, name) => {
    if (hex) return String.fromCodePoint(parseInt(hex, 16));
    if (dec) return String.fromCodePoint(parseInt(dec, 10));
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
    return u.host !== 'site.invalid';
  });
}

/** The URLs a stylesheet imports or references with url(), data: URLs excluded. */
function cssReferences(source) {
  // A CSS escape (`\68 ` or `\:`) means the character it names, as a browser
  // reads it, so the stylesheet is unescaped before its URLs are read.
  const css = source.replace(/\\(?:([0-9a-f]{1,6})\s?|([^\n0-9a-f]))/gi, (all, hex, ch) =>
    hex ? String.fromCodePoint(Math.min(parseInt(hex, 16), 0x10ffff) || 0xfffd) : ch,
  );
  const refs = [];
  for (const m of css.matchAll(CSS_URL_RE)) refs.push(m[1] ?? m[2] ?? m[3] ?? '');
  for (const m of css.matchAll(CSS_IMPORT_RE)) refs.push(m[1]);
  for (const m of css.matchAll(CSS_IMAGE_SET_RE)) {
    for (const s of m[1].matchAll(CSS_STRING_RE)) refs.push(s[1] ?? s[2]);
  }
  return refs.filter((ref) => !/^\s*data:/i.test(ref));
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
  const file = path.join(OUT_DIR, decodeURIComponent(parse(href)?.pathname ?? href));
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
      if (!NON_ORIGIN_SOURCE_RE.test(source)) {
        failures.push(`${page}: ${name} names an origin other than the site's own: ${source}`);
      }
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
  for (const [where, css] of pageCss) {
    for (const ref of cssReferences(css)) {
      if (offSite(ref)) {
        failures.push(`${page}: ${where} references a URL off the site: ${ref}`);
      }
    }
  }

  // The fonts are files of the site, and the smallest are inlined as data:.
  const fontSources = policyDirectives.get('font-src');
  if (!fontSources) {
    failures.push(`${page}: policy has no font-src, so fonts fall back to default-src`);
  } else {
    if (!fontSources.includes("'self'")) {
      failures.push(`${page}: font-src does not allow 'self', where the site serves its fonts`);
    }
    if (pageCss.some(([, css]) => INLINE_FONT_RE.test(css)) && !fontSources.includes('data:')) {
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
