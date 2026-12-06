/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

import {execSync} from 'node:child_process';
import * as fs from 'node:fs';
import * as path from 'node:path';
import {themes as prismThemes} from 'prism-react-renderer';
import type {Config} from '@docusaurus/types';
import type * as Preset from '@docusaurus/preset-classic';

// Resolved at build time and exposed to the landing page via `customFields`.
// Precedence: APP_VERSION env (CI override) > latest git tag > 'dev' (shallow
// clone or pre-tag checkout). Keeping this logic in config avoids shipping a
// hardcoded version string that drifts from releases. Only stable `vX.Y.Z`
// tags are ever published (RCs live on the floating `:rc` Docker tag pushed
// from main by ci.yml, not as git tags), so no pre-release filter is needed.
function resolveAppVersion(): string {
  if (process.env.APP_VERSION) return process.env.APP_VERSION;
  try {
    return execSync('git describe --tags --abbrev=0', {
      stdio: ['ignore', 'pipe', 'ignore'],
    })
      .toString()
      .trim();
  } catch {
    return 'dev';
  }
}

// Parsed from go/go.mod so the landing page tracks the toolchain the binary
// is actually built against. We surface only MAJOR.MINOR to match the marketing
// style used elsewhere on the page (e.g. "go X.Y+").
function resolveGoVersion(): string {
  const modPath = path.join(__dirname, 'go', 'go.mod');
  const src = fs.readFileSync(modPath, 'utf8');
  const match = src.match(/^go\s+(\d+\.\d+)(?:\.\d+)?/m);
  if (!match) throw new Error(`Could not parse Go version from ${modPath}`);
  return `Go ${match[1]}`;
}

const resourcesDir = path.join(__dirname, 'go', 'nl6', 'resources');

// The parts the Go loader reads from a device type directory: every entry
// that is not a directory and ends in .json (loadSpecificResourcesFromDir in
// resources.go).
function profileParts(dir: string): string[] {
  return fs
    .readdirSync(dir, {withFileTypes: true})
    .filter((f) => !f.isDirectory() && f.name.endsWith('.json'))
    .map((f) => path.join(dir, f.name));
}

// Counted at build time so the landing page's scale strip follows the
// profiles: the parts of every device type directory. _common is not a
// device type directory.
function countResourceFiles(): number {
  let count = 0;
  for (const dir of fs.readdirSync(resourcesDir, {withFileTypes: true})) {
    if (!dir.isDirectory() || dir.name === '_common') continue;
    count += profileParts(path.join(resourcesDir, dir.name)).length;
  }
  if (count === 0) throw new Error(`No resource files under ${resourcesDir}`);
  return count;
}

// The SSH commands of linux_server: the `ssh` entries of all its parts, which
// the loader merges. `exit` and `quit` are handled in code and are not
// counted.
function countLinuxSSHCommands(): number {
  const dir = path.join(resourcesDir, 'linux_server');
  // The SSH server answers the first case-insensitive match, so a repeated
  // command is counted once.
  const commands = new Set<string>();
  for (const part of profileParts(dir)) {
    let ssh: unknown;
    try {
      ssh = JSON.parse(fs.readFileSync(part, 'utf8'))?.ssh;
    } catch (err) {
      throw new Error(`Could not parse ${part}: ${(err as Error).message}`);
    }
    if (!Array.isArray(ssh)) continue;
    for (const entry of ssh) commands.add(String(entry.command).toLowerCase());
  }
  if (commands.size === 0) throw new Error(`No ssh commands under ${dir}`);
  return commands.size;
}

const config: Config = {
  title: 'nl6',
  tagline: 'Network device simulator — SNMP/SSH/HTTPS at 30,000-device scale',
  favicon: 'img/nl6-logo.svg',

  future: {
    v4: true,
  },

  // Canonical published URL — custom domain at the apex.
  url: 'https://nl6.eu',
  baseUrl: '/',

  // GitHub Pages deployment config.
  organizationName: 'labmonkeys-space',
  projectName: 'nl6',
  trailingSlash: false,

  // Strict mode: fail the build on any broken link or anchor.
  onBrokenLinks: 'throw',
  onBrokenAnchors: 'throw',

  markdown: {
    mermaid: true,
    hooks: {
      onBrokenMarkdownLinks: 'throw',
    },
  },

  themes: [
    '@docusaurus/theme-mermaid',
    [
      // Local full-text search. Algolia DocSearch is out of scope for phase 1
      // (application process is multi-day); swap later without docs churn.
      '@easyops-cn/docusaurus-search-local',
      {
        hashed: true,
        language: ['en'],
        indexDocs: true,
        indexBlog: false,
        docsRouteBasePath: '/',
      },
    ],
  ],

  plugins: [
    // Mermaid pulls in langium → vscode-languageserver-types, whose UMD
    // bundle does a dynamic `require(...)` webpack cannot statically analyze,
    // emitting a benign "Critical dependency" warning on every build. Silence
    // only that one warning (matched by module + message) so genuine warnings
    // stay visible.
    () => ({
      name: 'ignore-langium-umd-warning',
      configureWebpack: () => ({
        ignoreWarnings: [
          {
            module: /vscode-languageserver-types/,
            message: /Critical dependency/,
          },
        ],
      }),
    }),

    // Old URLs from before the docs/explanation/ section existed. Each entry
    // emits a static HTML page at the old path that forwards to the new one,
    // so bookmarks and search-engine results keep working. Each stub carries
    // an inline redirect script. scripts/inject-csp.mjs hashes it into the
    // CSP after `docusaurus build` exits, not in a postBuild hook: Docusaurus
    // runs postBuild hooks concurrently, so a hook can miss these stubs.
    [
      '@docusaurus/plugin-client-redirects',
      {
        redirects: [
          {from: '/reference/architecture', to: '/explanation/architecture'},
          {from: '/ops/kubernetes', to: '/explanation/kubernetes'},
          {from: '/reference/snmp-data-fidelity', to: '/explanation/snmp-data-fidelity'},
          {from: '/reference/loadtest-collector-ceiling', to: '/explanation/loadtest-collector-ceiling'},
          {from: '/reference/loadtest-scenarios', to: '/ops/loadtest-scenarios'},
          {from: '/reference/loadtest-runbooks', to: '/ops/loadtest-runbooks'},
          // Retired: migration guide for flags removed in v0.5.0.
          {from: '/ops/migration-per-device-exports', to: '/reference/cli-flags'},
          // Retired: design plans for external repositories (probler, l8parser).
          {from: ['/reference/gpu/proto-model', '/reference/gpu/pollaris'], to: '/reference/gpu'},
        ],
      },
    ],
  ],

  i18n: {
    defaultLocale: 'en',
    locales: ['en'],
  },

  customFields: {
    appVersion: resolveAppVersion(),
    license: 'Apache-2.0',
    goVersion: resolveGoVersion(),
    resourceFileCount: countResourceFiles(),
    linuxSSHCommandCount: countLinuxSSHCommands(),
    // Literals on purpose. GitHub normalises the `github:` key in
    // .github/FUNDING.yml to the *profile* URL (github.com/indigo423), not the
    // sponsors checkout — so these must not be derived from that file.
    sponsorUrl: 'https://github.com/sponsors/indigo423',
    koFiUrl: 'https://ko-fi.com/indigo423',
  },

  presets: [
    [
      'classic',
      {
        docs: {
          path: 'docs',
          routeBasePath: '/',
          sidebarPath: './sidebars.ts',
          editUrl: 'https://github.com/labmonkeys-space/nl6/edit/main/',
          // docs/superpowers/ holds design specs and implementation plans
          // (working documents committed for the engineering record). They
          // are not site pages: excluded here so the build never routes
          // them, and scripts/check-doc-orphans.mjs skips the same prefix.
          // Setting `exclude` REPLACES the plugin defaults, so they are
          // restated.
          exclude: [
            '**/_*.{js,jsx,ts,tsx,md,mdx}',
            '**/_*/**',
            '**/*.test.{js,jsx,ts,tsx}',
            '**/__tests__/**',
            'superpowers/**',
          ],
        },
        blog: false,
        theme: {
          customCss: ['./src/css/custom.css', './src/css/mermaid.css'],
        },
      } satisfies Preset.Options,
    ],
  ],

  themeConfig: {
    colorMode: {
      respectPrefersColorScheme: true,
    },
    // Mermaid measures label text with its own font setting, so Inter has to
    // be set here: a CSS font change after the render clips the labels. The
    // colours come from src/css/mermaid.css, which follows the colour mode.
    mermaid: {
      theme: {light: 'base', dark: 'base'},
      options: {
        fontFamily: '"Inter", -apple-system, BlinkMacSystemFont, "Segoe UI", system-ui, sans-serif',
      },
    },
    navbar: {
      logo: {
        alt: 'nl6 — network device simulator',
        // The original logo is drawn for a dark background: its off-white
        // and light green parts vanish on the light navbar. The light variant
        // draws the off-white parts in ink and the light green ones in the
        // brand green #319c46, 3.5:1 on white, above the 3:1 a graphic needs.
        src: 'img/nl6-logo-with-text-light.svg',
        srcDark: 'img/nl6-logo-with-text.svg',
      },
      items: [
        {
          to: '/getting-started',
          activeBasePath: 'getting-started',
          position: 'left',
          label: 'Getting Started',
        },
        {
          to: '/ops',
          activeBasePath: 'ops',
          position: 'left',
          label: 'Ops',
        },
        {
          to: '/reference',
          activeBasePath: 'reference',
          position: 'left',
          label: 'Reference',
        },
        {
          to: '/explanation',
          activeBasePath: 'explanation',
          position: 'left',
          label: 'Explanation',
        },
        {
          href: 'https://github.com/labmonkeys-space/nl6',
          label: 'GitHub',
          position: 'right',
        },
      ],
    },
    footer: {
      style: 'dark',
      links: [
        {
          title: 'Docs',
          items: [
            {label: 'Quick Start', to: '/getting-started/quick-start'},
            {label: 'CLI Flags', to: '/reference/cli-flags'},
            {label: 'Web API', to: '/reference/web-api'},
          ],
        },
        {
          title: 'Project',
          items: [
            {
              label: 'GitHub',
              href: 'https://github.com/labmonkeys-space/nl6',
            },
            {
              label: 'Issues',
              href: 'https://github.com/labmonkeys-space/nl6/issues',
            },
            {
              label: 'Releases',
              href: 'https://github.com/labmonkeys-space/nl6/releases',
            },
          ],
        },
        {
          title: 'Legal',
          items: [
            {label: 'Imprint', to: '/imprint'},
            {label: 'Privacy', to: '/privacy'},
          ],
        },
      ],
      copyright: `© ${new Date().getFullYear()} Labmonkeys Space. Licensed under Apache-2.0. Built with Docusaurus.`,
    },
    prism: {
      theme: prismThemes.github,
      darkTheme: prismThemes.dracula,
      additionalLanguages: ['bash', 'yaml', 'json', 'go', 'python', 'diff'],
    },
  } satisfies Preset.ThemeConfig,
};

export default config;
