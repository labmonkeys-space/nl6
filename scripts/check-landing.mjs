#!/usr/bin/env node
/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 *
 * check-landing.mjs — fail the docs build when the landing page no longer
 * says what the docs say, or its quick start no longer copies what it shows.
 *
 * It reads the built page, build/index.html, so it checks what a visitor
 * gets on first load, and compares it with the docs where the page
 * summarises them:
 *
 *   - the quick-start tabs: the first one selected on load, only that one in
 *     the Tab order, each tab paired with its own panel, only its panel shown;
 *   - every command block: its Copy button reads "Copy", is named after the
 *     block's label, and copies exactly the commands the block shows,
 *     without the prompts, never a comment line, never the Debian and the
 *     RPM steps together; shell blocks carry a prompt on each command and
 *     Nix blocks none;
 *   - the commands themselves: each line is a line of the tab's getting-
 *     started page, the release version standing for <version>, or one of
 *     the few lines named in LANDING_ONLY (a flat Nix path also matches the
 *     nested setting it stands for);
 *   - the device types: the categories, in order, and every name and port,
 *     GPU or channel detail against the tables of reference/device-types.md,
 *     and the counts derived from them where the page shows them;
 *   - the figures: the device ceiling against ops/scaling.md, the number of
 *     push protocols against the protocol row of reference/loadtest-api.md;
 *   - the hero terminal: one row per line of its script in the first render.
 *     The check reads markup, not layout, so a stylesheet rule that hides
 *     those rows is out of its sight.
 *
 * Run against build/ after `npm run build`:
 *   node scripts/check-landing.mjs [build-dir]
 */

import {readFileSync} from 'node:fs';
import path from 'node:path';
import {TERMINAL_SCRIPT} from '../src/components/Landing/data.ts';

const OUT_DIR = process.argv[2] ?? 'build';
const DOCS = new URL('../docs/', import.meta.url);
const readDoc = (p) => readFileSync(new URL(p, DOCS), 'utf8');
const html = readFileSync(path.join(OUT_DIR, 'index.html'), 'utf8');
const failures = [];
const fail = (msg) => failures.push(msg);

// --- HTML helpers. The build minifies: attribute values may be unquoted,
// a quoted value may hold a raw `>`, and optional end tags (</p>, </li>)
// are dropped.

const TAG = String.raw`(?:[^>"']|"[^"]*"|'[^']*')*>`;
const ATTR_RE = /([a-zA-Z_:][-a-zA-Z0-9_:.]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;
function attrs(tag) {
  const out = {};
  for (const m of tag.replace(/^<[a-zA-Z0-9]+/, '').matchAll(ATTR_RE)) {
    out[m[1].toLowerCase()] = decode(m[2] ?? m[3] ?? m[4] ?? '');
  }
  return out;
}
function decode(s) {
  return s
    .replace(/&#x([0-9a-f]+);/gi, (_, h) => String.fromCodePoint(parseInt(h, 16)))
    .replace(/&#(\d+);/g, (_, d) => String.fromCodePoint(Number(d)))
    .replace(/&quot;/g, '"').replace(/&apos;/g, "'").replace(/&lt;/g, '<').replace(/&gt;/g, '>')
    .replace(/&nbsp;/g, '\u00a0').replace(/&amp;/g, '&');
}
// One pass over the fragment: a comment, a tag, or text. Only the text is
// kept, so nothing left behind can join into a new tag.
const PIECE_RE = new RegExp(`(<!--[\\s\\S]*?-->)|(</?[a-zA-Z0-9]+\\b${TAG})|([^<]+|<)`, 'g');
const stripTags = (frag) => [...frag.matchAll(PIECE_RE)].map((m) => m[3] ?? '').join('');
// The text of an HTML fragment, with React's text separators dropped.
const text = (frag) => decode(stripTags(frag));
// Every opening tag of the element `name` (any element when omitted), with
// its attributes and offsets.
function openTags(src, name = '[a-zA-Z0-9]+') {
  return [...src.matchAll(new RegExp(`<(${name})\\b${TAG}`, 'g'))]
    .map((m) => ({name: m[1], a: attrs(m[0]), at: m.index, end: m.index + m[0].length}));
}
const hasClass = (t, cls) => (t.a.class ?? '').split(/\s+/).includes(cls);
const tagsWithClass = (cls, src = html) => openTags(src).filter((t) => hasClass(t, cls));
// The inner HTML of the element opened at `start` (the end of its opening
// tag). Nested tags of the same name are counted. A <p> or <li> may have no
// end tag, so it also ends where the next block element starts or ends.
function inner(src, name, start) {
  if (name === 'p' || name === 'li') {
    const re = new RegExp(`</?(?:p|li|div|section|ul|ol|pre|h[1-6])\\b${TAG}`, 'g');
    re.lastIndex = start;
    const m = re.exec(src);
    return src.slice(start, m ? m.index : src.length);
  }
  const re = new RegExp(`<(/?)${name}\\b${TAG}`, 'g');
  re.lastIndex = start;
  let depth = 1;
  for (let m; (m = re.exec(src)); ) {
    depth += m[1] ? -1 : 1;
    if (depth === 0) return src.slice(start, m.index);
  }
  return src.slice(start);
}
const textOf = (cls, src = html) => tagsWithClass(cls, src).map((t) => text(inner(src, t.name, t.end)).trim());

// --- Quick-start tabs. Each tab, in page order, with the getting-started
// page its commands come from and whether its blocks are shell.

const TAB_SOURCES = {
  docker: {doc: 'getting-started/docker.md', shell: true},
  package: {doc: 'getting-started/install-packages.md', shell: true},
  source: {doc: 'getting-started/quick-start.md', shell: true},
  nixos: {doc: 'getting-started/install-packages.md', shell: false},
};
// Lines the page shows that its getting-started page does not, as the page
// writes them with the release version as <version>. The docs name the
// package downloads in prose, and the page starts the fleet its hero
// terminal shows (100 devices from 10.0.0.1), not the docs' examples.
const LANDING_ONLY = new Set([
  'curl -LO https://github.com/labmonkeys-space/nl6/releases/download/v<version>/nl6_<version>_amd64.deb',
  'curl -LO https://github.com/labmonkeys-space/nl6/releases/download/v<version>/nl6-<version>-1.x86_64.rpm',
  '-auto-start-ip 10.0.0.1 -auto-count 100',
  'sudo ./nl6 -auto-start-ip 10.0.0.1 -auto-count 100',
]);

const tabs = openTags(html, 'button').filter((t) => t.a.role === 'tab').map((t) => ({...t.a, label: text(inner(html, 'button', t.end)).trim()}));
const panels = openTags(html, 'div').filter((t) => t.a.role === 'tabpanel');
const tabIds = tabs.map((t) => t.id?.replace(/^qs-tab-/, ''));
if (JSON.stringify(tabIds) !== JSON.stringify(Object.keys(TAB_SOURCES))) {
  fail(`quick start: the tabs are ${JSON.stringify(tabIds)}, expected ${JSON.stringify(Object.keys(TAB_SOURCES))}`);
}
if (new Set(tabs.map((t) => t.label)).size !== tabs.length) fail(`quick start: two tabs share a label: ${JSON.stringify(tabs.map((t) => t.label))}`);
const selected = tabs.filter((t) => t['aria-selected'] === 'true');
if (selected.length !== 1) fail(`quick start: ${selected.length} tabs are selected on load, expected 1`);
else if (selected[0] !== tabs[0]) fail(`quick start: ${selected[0].id} is selected on load, expected the first tab, ${tabs[0]?.id}`);
for (const t of tabs) {
  const want = t['aria-selected'] === 'true' ? '0' : '-1';
  if (t.tabindex !== want) fail(`quick start: tab ${t.id} has tabindex ${t.tabindex}, expected ${want}`);
  const p = panels.find((x) => x.a.id === t['aria-controls']);
  if (!p) fail(`quick start: tab ${t.id} controls ${t['aria-controls']}, which is not a tabpanel`);
  else if (p.a['aria-labelledby'] !== t.id) fail(`quick start: panel ${p.a.id} is labelled by ${p.a['aria-labelledby']}, not by its tab ${t.id}`);
}
if (panels.length !== tabs.length) fail(`quick start: ${panels.length} panels for ${tabs.length} tabs`);
const shown = panels.filter((p) => !('hidden' in p.a));
if (shown.length !== 1) fail(`quick start: ${shown.length} panels are shown, expected 1`);
else if (selected.length === 1 && shown[0].a.id !== selected[0]['aria-controls']) {
  fail(`quick start: panel ${shown[0].a.id} is shown, but the selected tab controls ${selected[0]['aria-controls']}`);
}

// --- Command blocks: what a click copies against what the block shows, and
// against the docs.

// The release the package tab installs, from its note: "Release v0.41.0"
// after a tagged checkout, "Release dev" in a shallow one (the PR build).
// The docs write it <version> in the download path and the package names.
const release = textOf('nl6-qs__note').map((t) => /^Release v?([^\s,]+),/.exec(t)?.[1]).find(Boolean);
if (!release) fail('quick start: no "Release <version>," note on the package tab');
const asDocs = (line) => (release
  ? line.split(`/v${release}/`).join('/v<version>/').split(`nl6_${release}_`).join('nl6_<version>_').split(`nl6-${release}-`).join('nl6-<version>-')
  : line);
const docLines = new Map();
const linesOf = (doc) => {
  if (!docLines.has(doc)) docLines.set(doc, new Set(readDoc(doc).split('\n').map((l) => l.trim())));
  return docLines.get(doc);
};

let copies = 0;
for (const p of panels) {
  const id = p.a.id?.replace(/^qs-panel-/, '');
  const source = TAB_SOURCES[id];
  const tabLabel = tabs.find((t) => t['aria-controls'] === p.a.id)?.label;
  const body = inner(html, 'div', p.end);
  const blocks = tagsWithClass('nl6-qs__block', body);
  if (blocks.length === 0) fail(`quick start: panel ${p.a.id} has no command block`);
  for (const b of blocks) {
    const block = inner(body, 'div', b.end);
    const btn = tagsWithClass('nl6-qs__copy', block);
    const pre = tagsWithClass('nl6-qs__code', block);
    const comment = textOf('nl6-qs__comment', block)[0] ?? '';
    if (btn.length !== 1 || pre.length !== 1) {
      fail(`quick start: a block of ${p.a.id} has ${btn.length} Copy button(s) and ${pre.length} code block(s), expected 1 and 1`);
      continue;
    }
    copies++;
    const copy = btn[0].a['data-copy'];
    const what = btn[0].a['aria-label'];
    // The label shows as "# label"; an unlabelled block is named after its tab.
    const label = comment.startsWith('# ') ? comment.slice(2) : tabLabel;
    if (comment !== '' && !comment.startsWith('# ')) fail(`quick start: a block of ${p.a.id} is labelled "${comment}", expected "# <label>"`);
    if (/\bundefined\b/.test(comment) || what !== `Copy: ${label}`) fail(`quick start: a block of ${p.a.id} labelled "${comment}" has a Copy button named "${what}", expected "Copy: ${label}"`);
    const btnText = text(inner(block, 'button', btn[0].end)).trim();
    if (btnText !== 'Copy') fail(`quick start: "${what}" reads "${btnText}" on load, expected "Copy"`);
    if (!copy) { fail(`quick start: "${what}" copies nothing`); continue; }
    // The block as shown, without the "$ " prompts, is the copy plus the last newline.
    const code = inner(block, 'pre', pre[0].end);
    const prompts = tagsWithClass('nl6-qs__prompt', code);
    const showed = text(prompts.reduceRight((s, t) => {
      const close = s.indexOf('</span>', t.end);
      return s.slice(0, t.at) + s.slice(close + '</span>'.length);
    }, code));
    if (showed !== `${copy}\n`) {
      fail(`quick start: "${what}" copies\n      ${JSON.stringify(copy)}\n    but its block shows\n      ${JSON.stringify(showed)}`);
    }
    // One <span> per command; a shell command opens with a prompt.
    const commands = openTags(code, 'span').filter((t) => !t.a.class).length;
    if (source && prompts.length !== (source.shell ? commands : 0)) {
      fail(`quick start: "${what}" shows ${prompts.length} prompt(s) for ${commands} ${source.shell ? 'shell' : 'Nix'} command(s), expected ${source.shell ? commands : 0}`);
    }
    if (copy.split('\n').some((l) => l.trimStart().startsWith('#'))) fail(`quick start: "${what}" copies a comment line`);
    if ((/\.deb\b|\bapt\b/.test(copy)) && (/\.rpm\b|\bdnf\b/.test(copy))) fail(`quick start: "${what}" copies the Debian and the RPM steps together`);
    if (source) {
      for (const line of copy.split('\n').map((l) => asDocs(l.trim()))) {
        // The page writes Nix settings as flat paths (services.nl6.enable =
        // true;) where the docs nest them (services.nl6 = { enable = true; }),
        // so a Nix line also matches the same value under its last name.
        const leaf = source.shell ? null : /^[\w.-]+\.([\w-]+ = .*)$/.exec(line)?.[1];
        const inDoc = linesOf(source.doc).has(line) || (leaf !== undefined && leaf !== null && linesOf(source.doc).has(leaf));
        if (!inDoc && !LANDING_ONLY.has(line)) fail(`quick start: "${what}" copies a line that is not in ${source.doc}: ${line}`);
      }
    }
  }
}

// --- Device types against docs/reference/device-types.md.

// Landing category → section of device-types.md, in the page's order.
const CATEGORY_SECTIONS = {
  'Core Routers': 'Core routers',
  'Edge Routers': 'Edge routers',
  'DC Switches': 'Data center switches',
  'Campus Switches': 'Campus switches',
  'Firewalls': 'Firewalls',
  'Servers': 'Servers',
  'GPU Servers': 'GPU servers',
  'Storage': 'Storage systems',
  'Optical': 'Optical transport',
};
// The page shortens one name. Every other name is the doc's, as written.
const NAME_ALIASES = {'AWS S3': 'AWS S3 Storage'};

function docTables(md) {
  const sections = {};
  let heading = null;
  let cols = null;
  for (const line of md.split('\n')) {
    const h = /^## (.+)$/.exec(line);
    if (h) { heading = h[1].trim(); cols = null; continue; }
    if (!line.startsWith('|')) { cols = null; continue; }
    if (!heading) continue;
    const cells = line.slice(1, line.endsWith('|') ? -1 : undefined).split('|').map((c) => c.trim());
    if (!cols) { cols = cells; sections[heading] ??= []; continue; }
    if (cells.every((c) => /^:?-+:?$/.test(c))) continue;
    sections[heading].push(Object.fromEntries(cols.map((c, i) => [c, cells[i] ?? ''])));
  }
  return sections;
}
const docs = docTables(readDoc('reference/device-types.md'));
// The device sections of the doc, in its order. The page must show exactly
// these, in the same order, each once.
const deviceSections = Object.keys(docs).filter((s) => docs[s].length && 'Device' in docs[s][0]);
const cats = tagsWithClass('nl6-cat').map((c) => ({c, body: inner(html, 'div', c.end)}))
  .map(({body}) => ({body, name: textOf('nl6-cat__t', body)[0]}));
const pageSections = cats.map((c) => CATEGORY_SECTIONS[c.name] ?? `(unmapped: ${c.name})`);
if (JSON.stringify(pageSections) !== JSON.stringify(deviceSections)) {
  fail(`device types: the page shows the sections ${JSON.stringify(pageSections)}, device-types.md has ${JSON.stringify(deviceSections)}`);
}
const escapeRe = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
for (const {body, name} of cats) {
  const section = CATEGORY_SECTIONS[name];
  if (!section || !docs[section]) continue;
  const rows = tagsWithClass('nl6-cat__row', body).map((r) => {
    const li = inner(body, 'li', r.end);
    return {n: textOf('nl6-cat__name', li)[0], d: textOf('nl6-cat__detail', li)[0]};
  });
  const want = docs[section];
  const got = rows.map((r) => NAME_ALIASES[r.n] ?? r.n);
  if (JSON.stringify(got) !== JSON.stringify(want.map((w) => w.Device))) {
    fail(`device types: ${name} lists ${JSON.stringify(got)}, device-types.md "${section}" lists ${JSON.stringify(want.map((w) => w.Device))}`);
    continue;
  }
  rows.forEach((r, i) => {
    const w = want[i];
    let expect;
    if ('Ports' in w) expect = `${w.Ports} ports`;
    else if ('GPUs' in w) expect = `${w.GPUs} GPUs × ${w['VRAM/GPU']}`;
    else if ('Channels' in w) expect = w.Channels;
    if (expect === undefined) {
      if (r.d) fail(`device types: ${r.n} shows "${r.d}", but device-types.md gives no ports, GPUs or channels for it`);
    } else if (r.d !== expect) {
      // A detail may add a fact after " · ", as whole words of the row's description.
      const extra = r.d?.startsWith(`${expect} · `) ? r.d.slice(expect.length + 3) : null;
      const inDescription = extra !== null && new RegExp(`(^|[\\s(])${escapeRe(extra)}($|[\\s),.;])`).test(w.Description ?? '');
      if (!inDescription) fail(`device types: ${r.n} shows ${r.d ? `"${r.d}"` : 'no detail'}, device-types.md says "${expect}"`);
    }
  });
}

// The counts the build derives from the same list: each category's count,
// the type and category figures, the section title and the fit strip.
const typeTotal = cats.reduce((n, c) => n + tagsWithClass('nl6-cat__row', c.body).length, 0);
for (const c of cats) {
  const n = tagsWithClass('nl6-cat__row', c.body).length;
  const said = textOf('nl6-cat__count', c.body)[0];
  if (said !== `${n} ${n === 1 ? 'type' : 'types'}`) fail(`device types: ${c.name} says "${said}" for ${n} rows`);
}
const typesFigure = tagsWithClass('nl6-fig').map((t) => text(inner(html, 'div', t.end)))
  .find((s) => /device types in/.test(s));
if (typesFigure !== `${typeTotal}device types in ${cats.length} categories`) fail(`figures: the type figure reads "${typesFigure}" for ${typeTotal} types in ${cats.length} categories`);
if (!(textOf('nl6-h2').find((t) => /types, from the core/.test(t)) ?? '').startsWith(`${typeTotal} types,`)) fail(`device types: the section title does not say ${typeTotal} types`);
if (!textOf('nl6-fit__small').some((t) => t.startsWith(`${typeTotal} types,`))) fail(`figures: the fit strip does not say ${typeTotal} types`);

// --- Figures the docs state.

function figure(label) {
  const f = tagsWithClass('nl6-fig').map((t) => inner(html, 'div', t.end))
    .find((body) => textOf('nl6-fig__label', body)[0]?.startsWith(label));
  return f === undefined ? undefined : textOf('nl6-fig__num', f)[0];
}
const ceiling = /^description: ".*?up to ([\d,]+) simulated devices/m.exec(readDoc('ops/scaling.md'))?.[1];
if (!ceiling) fail('figures: no "up to N simulated devices" in the description of ops/scaling.md');
else {
  if (figure('devices on one host') !== ceiling) fail(`figures: the page says ${figure('devices on one host')} devices on one host, ops/scaling.md says ${ceiling}`);
  const hero = textOf('nl6-hero__body');
  if (hero.length !== 1 || !hero[0].includes(`up to ${ceiling} `)) fail(`figures: the hero text does not say "up to ${ceiling}"`);
  if (!textOf('nl6-fit__big').includes(`${ceiling} devices`)) fail(`figures: the fit strip does not say "${ceiling} devices"`);
}
const protoRow = readDoc('reference/loadtest-api.md').split('\n').find((l) => l.startsWith('| `protocol` |'));
const protocols = new Set([...(protoRow ?? '').matchAll(/`"([a-z0-9-]+)"`/g)].map((m) => m[1]));
if (protocols.size === 0) fail('figures: no protocol row in reference/loadtest-api.md');
else if (figure('push protocols') !== String(protocols.size)) {
  fail(`figures: the page says ${figure('push protocols')} push protocols, reference/loadtest-api.md lists ${protocols.size}`);
}

// --- Hero terminal: one row per script line in the first render, none hidden.

const term = tagsWithClass('nl6-term__body')[0];
const termRows = term ? tagsWithClass('nl6-tl', inner(html, 'div', term.end)) : [];
const visible = termRows.filter((r) => !('hidden' in r.a)).length;
if (visible !== TERMINAL_SCRIPT.length) fail(`hero terminal: the first render has ${visible} visible rows for ${TERMINAL_SCRIPT.length} script lines`);

if (failures.length > 0) {
  console.error(`check-landing: ${failures.length} problem(s):`);
  for (const f of failures) console.error(`  - ${f}`);
  process.exit(1);
}
console.log(`check-landing: OK — ${tabs.length} tabs, ${copies} command blocks, ${cats.length} device categories, figures and terminal agree with the docs`);
