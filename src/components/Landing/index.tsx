/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

import React, {useCallback, useEffect, useRef, useState} from 'react';
import useBaseUrl from '@docusaurus/useBaseUrl';
import useDocusaurusContext from '@docusaurus/useDocusaurusContext';
import Terminal from './Terminal';
import {
  ASKED,
  CATEGORIES,
  CATEGORY_COUNT,
  DOCS,
  EXPERIMENTAL,
  EXTRAS,
  LOADTEST_STEPS,
  SENT,
  SURFACES,
  TYPE_COUNT,
} from './data';

type HeroMeta = {
  appVersion: string;
  license: string;
  goVersion: string;
  resourceFileCount: number;
  linuxSSHCommandCount: number;
  sponsorUrl: string;
  koFiUrl: string;
};

/**
 * Disclosure offering the two funding platforms. Deliberately NOT an ARIA menu:
 * role="menu" obliges arrow-key roving focus, which two links do not need and
 * this does not implement — announcing a menu whose arrow keys are dead is worse
 * than a plain disclosure. Tab order reaches both links.
 */
function SponsorMenu({sponsorUrl, koFiUrl}: {sponsorUrl: string; koFiUrl: string}) {
  const [open, setOpen] = useState(false);
  const wrapRef = useRef<HTMLSpanElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);

  // Stable identity: the effect below lists this in its dep array, so an inline
  // closure would tear down and reinstall both document listeners on every
  // render while the panel is open (same reasoning as Mermaid/index.tsx:67-69).
  const close = useCallback((restoreFocus: boolean) => {
    setOpen(false);
    if (restoreFocus) {
      triggerRef.current?.focus({preventScroll: true});
    }
  }, []);

  // Listeners live in an effect so the server-side render never touches
  // `document` — Docusaurus prerenders this page at build time.
  useEffect(() => {
    if (!open) {
      return;
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        close(true);
      }
    };
    const onPointerDown = (e: PointerEvent) => {
      if (!wrapRef.current?.contains(e.target as Node)) {
        close(false); // Clicking elsewhere shouldn't yank focus back.
      }
    };
    document.addEventListener('keydown', onKeyDown);
    document.addEventListener('pointerdown', onPointerDown);
    return () => {
      document.removeEventListener('keydown', onKeyDown);
      document.removeEventListener('pointerdown', onPointerDown);
    };
  }, [open, close]);

  return (
    <span className="nl6-hero__sponsor-wrap" ref={wrapRef}>
      <button
        type="button"
        ref={triggerRef}
        className="nl6-hero__sponsor"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}>
        <span className="nl6-hero__sponsor-emoji" aria-hidden="true">🍻</span> Sponsor
        <span className="nl6-hero__sponsor-caret" aria-hidden="true">▾</span>
      </button>
      {open && (
        <span className="nl6-hero__sponsor-menu">
          <a href={sponsorUrl}>GitHub Sponsors</a>
          <a href={koFiUrl}>Ko-fi</a>
        </span>
      )}
    </span>
  );
}

function Icon({name}: {name: string}) {
  const c = {width: 20, height: 20, viewBox: '0 0 18 18', fill: 'none', stroke: 'currentColor', strokeWidth: 1.4, 'aria-hidden': true} as const;
  switch (name) {
    case 'proto':
      return (
        <svg {...c}>
          <path d="M2 5h14M2 9h14M2 13h14" />
          <circle cx="5" cy="5" r="0.8" fill="currentColor" />
          <circle cx="10" cy="9" r="0.8" fill="currentColor" />
          <circle cx="13" cy="13" r="0.8" fill="currentColor" />
        </svg>
      );
    case 'gpu':
      return (<svg {...c}><rect x="2" y="4" width="14" height="10" /><rect x="4" y="6" width="4" height="3" /><rect x="10" y="6" width="4" height="3" /><path d="M4 11h10" /></svg>);
    case 'isol':
      return (<svg {...c}><rect x="2" y="2" width="14" height="14" strokeDasharray="2 2" /><rect x="5" y="5" width="8" height="8" /></svg>);
    case 'metric':
      return (<svg {...c}><path d="M2 13 L5 9 L8 11 L11 5 L14 8 L16 7" /></svg>);
    default:
      return null;
  }
}

function Arrow() {
  return (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M5 12h14" /><path d="m13 6 6 6-6 6" />
    </svg>
  );
}

function SectionHead({eyebrow, id, title, lead}: {eyebrow: string; id: string; title: string; lead?: string}) {
  return (
    <div className="nl6-head">
      <span className="nl6-eyebrow">{eyebrow}</span>
      <h2 id={id} className="nl6-h2">{title}</h2>
      {lead && <p className="nl6-lead">{lead}</p>}
    </div>
  );
}

// A link through useBaseUrl. A separate component so the hook runs once per
// link at render time, which keeps base-url resolution SSR-safe.
function Link({to, className, children}: {to: string; className?: string; children: React.ReactNode}) {
  const href = useBaseUrl(to);
  return <a href={href} className={className}>{children}</a>;
}

type Tab = {id: string; label: string; note: string; lines: string[]};

function QuickStartTabs({tabs}: {tabs: Tab[]}) {
  const [active, setActive] = useState(tabs[0].id);
  const [copied, setCopied] = useState(false);
  const tab = tabs.find((t) => t.id === active) ?? tabs[0];
  return (
    <div className="nl6-qs">
      <div role="tablist" aria-label="Install method" className="nl6-qs__tabs">
        {tabs.map((t) => (
          <button
            key={t.id}
            type="button"
            role="tab"
            id={`qs-tab-${t.id}`}
            aria-selected={t.id === active}
            aria-controls="qs-panel"
            className="nl6-qs__tab"
            onClick={() => { setActive(t.id); setCopied(false); }}>
            {t.label}
          </button>
        ))}
      </div>
      <div role="tabpanel" id="qs-panel" aria-labelledby={`qs-tab-${tab.id}`} className="nl6-qs__panel">
        <div className="nl6-qs__bar">
          <span className="nl6-qs__note">{tab.note}</span>
          <button
            type="button"
            className="nl6-qs__copy"
            onClick={() => {
              navigator.clipboard?.writeText(tab.lines.filter((l) => !l.startsWith('#')).join('\n'));
              setCopied(true);
              setTimeout(() => setCopied(false), 1200);
            }}>
            {copied ? 'Copied' : 'Copy'}
          </button>
        </div>
        <pre className="nl6-qs__code">
          {tab.lines.map((l, i) => (
            <span key={i} className={l.startsWith('#') ? 'nl6-qs__comment' : undefined}>
              {!l.startsWith('#') && !l.startsWith(' ') && <span className="nl6-qs__prompt">$ </span>}
              {l}
              {'\n'}
            </span>
          ))}
        </pre>
      </div>
    </div>
  );
}

export default function Landing(): React.JSX.Element {
  const {siteConfig} = useDocusaurusContext();
  const {appVersion, license, goVersion, resourceFileCount, linuxSSHCommandCount, sponsorUrl, koFiUrl} =
    siteConfig.customFields as HeroMeta;
  // Bare version (no leading "v") for package filenames; the release tag keeps
  // the "v". appVersion is resolved at build time, so these stay current.
  const ver = appVersion.replace(/^v/, '');

  const tabs: Tab[] = [
    {
      id: 'docker', label: 'docker', note: 'No toolchain. Needs NET_ADMIN, SYS_ADMIN and apparmor=unconfined.',
      lines: [
        'docker pull ghcr.io/labmonkeys-space/nl6:latest',
        'docker run --rm -it \\',
        '    --cap-add=NET_ADMIN \\',
        '    --cap-add=SYS_ADMIN \\',
        '    --security-opt apparmor=unconfined \\',
        '    --device=/dev/net/tun \\',
        '    --network=host \\',
        '    ghcr.io/labmonkeys-space/nl6:latest \\',
        '    -auto-start-ip 10.0.0.1 -auto-count 100',
      ],
    },
    {
      id: 'package', label: 'package', note: `Release ${appVersion}, .deb or .rpm. Runs as a systemd service.`,
      lines: [
        '# Debian, Ubuntu',
        `curl -LO https://github.com/labmonkeys-space/nl6/releases/download/v${ver}/nl6_${ver}_amd64.deb`,
        `sudo apt install ./nl6_${ver}_amd64.deb`,
        '# Rocky, AlmaLinux',
        `curl -LO https://github.com/labmonkeys-space/nl6/releases/download/v${ver}/nl6-${ver}-1.x86_64.rpm`,
        `sudo dnf install ./nl6-${ver}-1.x86_64.rpm`,
        '# then',
        'sudoedit /etc/nl6/nl6.conf',
        'sudo systemctl enable --now nl6',
      ],
    },
    {
      id: 'source', label: 'source', note: `Builds with make and ${goVersion}+. Running needs root.`,
      lines: [
        'git clone https://github.com/labmonkeys-space/nl6.git',
        'cd nl6',
        'make build GOARCH=$(go env GOARCH)',
        '# run from go/nl6, where resources/ and web/ sit',
        'cd go/nl6',
        'sudo ./nl6 -auto-start-ip 10.0.0.1 -auto-count 100',
      ],
    },
    {
      id: 'nixos', label: 'nixos', note: 'A flake with a NixOS module and a prebuilt binary cache.',
      lines: [
        '# flake.nix: the input',
        '  inputs.nl6.url = "github:labmonkeys-space/nl6?dir=deploy/packages/nix";',
        '# nixosSystem modules: the module and its settings',
        '  nl6.nixosModules.nl6',
        '  {',
        '    services.nl6.enable = true;',
        '    services.nl6.extraFlags = [ "-port" "8080" "-auto-start-ip" "10.42.0.1" "-auto-count" "100" ];',
        '    nix.settings.substituters = [ "https://nl6.cachix.org" ];',
        '    nix.settings.trusted-public-keys = [ "nl6.cachix.org-1:nfaq8JEbMcARjzc/oPyNIrcQrXKe13phUtMg0RucnLA=" ];',
        '  }',
      ],
    },
  ];

  return (
    <main className="nl6-page">
      {/* Hero: a console band, dark in both modes. */}
      <section className="nl6-hero" aria-labelledby="hero-title">
        <div className="nl6-wrap nl6-hero__grid">
          <div className="nl6-hero__text">
            {/* Three flex children so the container gap spaces every segment
                alike — the metadata text is wrapped rather than left bare. */}
            <div className="nl6-hero__eyebrow">
              <span className="nl6-dot" />
              <span>{appVersion} · {license} · {goVersion} ·</span>
              <SponsorMenu sponsorUrl={sponsorUrl} koFiUrl={koFiUrl} />
            </div>
            <h1 id="hero-title" className="nl6-hero__title">
              A whole network on one Linux host, for the monitoring tools you build.
            </h1>
            <p className="nl6-hero__body">
              nl6 simulates up to 30,000 routers, switches, firewalls, servers, GPU servers and
              storage systems, each with its own IP. They answer SNMP, SSH and gNMI, a few answer
              NETCONF too, and they push flows, traps and syslog, so your collector meets a real
              fleet before production does.
            </p>
            <div className="nl6-hero__ctas">
              <a className="nl6-btn nl6-btn--primary" href="#quickstart">Start a fleet</a>
              <a className="nl6-btn nl6-btn--ghost" href="https://github.com/labmonkeys-space/nl6">View on GitHub</a>
            </div>
          </div>
          <div className="nl6-hero__side">
            <div className="nl6-fit">
              <div className="nl6-fit__label">How it fits</div>
              <div className="nl6-fit__row">
                <div className="nl6-fit__box nl6-fit__box--send">
                  <span className="nl6-fit__tag">NL6 FLEET</span>
                  <span className="nl6-fit__big">30,000 devices</span>
                  <span className="nl6-fit__small">{TYPE_COUNT} types, one IP each</span>
                </div>
                <span className="nl6-fit__arrow"><Arrow /></span>
                <div className="nl6-fit__box">
                  <span className="nl6-fit__tag nl6-fit__tag--plain">SIGNALS</span>
                  <span className="nl6-fit__big">Poll and push</span>
                  <span className="nl6-fit__small">SNMP, gNMI, NETCONF, flow, traps, syslog</span>
                </div>
                <span className="nl6-fit__arrow"><Arrow /></span>
                <div className="nl6-fit__box">
                  <span className="nl6-fit__tag nl6-fit__tag--plain">YOUR STACK</span>
                  <span className="nl6-fit__big">Under test</span>
                  <span className="nl6-fit__small">poller, collector, correlation</span>
                </div>
              </div>
            </div>
            <Terminal />
          </div>
        </div>
      </section>

      {/* Key figures, derived where the build can derive them. */}
      <section className="nl6-figures" aria-label="Key figures">
        <div className="nl6-wrap nl6-figures__grid">
          <div className="nl6-fig"><span className="nl6-fig__num">30,000</span><span className="nl6-fig__label">devices on one host, tested</span></div>
          <div className="nl6-fig"><span className="nl6-fig__num">{TYPE_COUNT}</span><span className="nl6-fig__label">device types in {CATEGORY_COUNT} categories</span></div>
          <div className="nl6-fig"><span className="nl6-fig__num">8</span><span className="nl6-fig__label">push protocols in load-test scenarios</span></div>
          <div className="nl6-fig"><span className="nl6-fig__num">{resourceFileCount}</span><span className="nl6-fig__label">JSON resource files behind the devices</span></div>
          <div className="nl6-fig"><span className="nl6-fig__num">{linuxSSHCommandCount}</span><span className="nl6-fig__label">SSH commands on the Linux server profile</span></div>
        </div>
      </section>

      {/* One state, every telemetry surface. */}
      <section className="nl6-sec" aria-labelledby="coherence-title">
        <div className="nl6-wrap">
          <SectionHead
            eyebrow="ONE STATE, EVERY SURFACE"
            id="coherence-title"
            title="When a link goes down, every telemetry surface agrees."
            lead="Each device has one interface state engine and one boot instant. A link change is broadcast once, and every surface you turned on reads it from there: the poll, the trap, the syslog line, the streaming update. Optionally the far end of a topology link goes down with it."
          />
          <div className="nl6-coh">
            <div className="nl6-card nl6-coh__event">
              <span className="nl6-label">EVENT</span>
              <span className="nl6-coh__title">ifOperStatus: up → down</span>
              <span className="nl6-coh__where">one interface of one device</span>
              <div className="nl6-rule" />
              <p className="nl6-coh__note">Set over REST, by a flap scenario, by an SNMP SET of ifAdminStatus or with a click in the web console's topology view.</p>
              <p className="nl6-coh__note">The far end of the link follows when link propagation is on.</p>
            </div>
            <div className="nl6-card nl6-coh__list">
              {SURFACES.map((s) => (
                <div key={s.name} className="nl6-coh__row">
                  <span className={`nl6-coh__name nl6-coh__name--${s.dir}`}>{s.name.toUpperCase()}</span>
                  <code className="nl6-coh__carries">{s.carries}</code>
                </div>
              ))}
            </div>
          </div>
        </div>
      </section>

      {/* Load tests. */}
      <section className="nl6-sec nl6-sec--alt" aria-labelledby="lt-title">
        <div className="nl6-wrap">
          <SectionHead
            eyebrow="LOAD TESTS WITH GROUND TRUTH"
            id="lt-title"
            title="Know exactly what your collector missed."
            lead="A scenario runs a bounded push experiment and counts every message nl6 sent. Diff that ledger against what your monitor received, and the loss is localized."
          />
          <ol className="nl6-steps">
            {LOADTEST_STEPS.map((s) => (
              <li key={s.n} className="nl6-step">
                <span className="nl6-step__n">{s.n}</span>
                <span className="nl6-step__t">{s.title}</span>
                <span className="nl6-step__b">{s.body}</span>
              </li>
            ))}
          </ol>
          <Link to="/ops/loadtest-scenarios" className="nl6-more">Run a load-test scenario →</Link>
        </div>
      </section>

      {/* Protocols. */}
      <section className="nl6-sec" aria-labelledby="proto-title">
        <div className="nl6-wrap">
          <SectionHead eyebrow="PROTOCOLS" id="proto-title" title="Polled, streamed and pushed." />
          <div className="nl6-proto">
            <div className="nl6-card">
              <span className="nl6-card__t">Your tools ask, nl6 answers</span>
              <div className="nl6-chips">
                {ASKED.map((p) => <span key={p} className="nl6-chip nl6-chip--ask">{p}</span>)}
              </div>
            </div>
            <div className="nl6-card">
              <span className="nl6-card__t">nl6 sends, your collectors receive</span>
              <div className="nl6-chips">
                {SENT.map((p) => <span key={p} className="nl6-chip nl6-chip--send">{p}</span>)}
                {EXPERIMENTAL.map((p) => <span key={p} className="nl6-chip nl6-chip--exp">{p} · experimental</span>)}
              </div>
            </div>
          </div>
          <div className="nl6-extras">
            {EXTRAS.map((f) => (
              <div key={f.title} className="nl6-extra">
                <span className="nl6-extra__ic"><Icon name={f.icon} /></span>
                <span className="nl6-extra__t">{f.title}</span>
                <span className="nl6-extra__b">{f.body}</span>
              </div>
            ))}
          </div>
        </div>
      </section>

      {/* Device types. */}
      <section className="nl6-sec nl6-sec--alt" aria-labelledby="dev-title">
        <div className="nl6-wrap">
          <div className="nl6-head-row">
            <SectionHead eyebrow="DEVICE TYPES" id="dev-title" title={`${TYPE_COUNT} types, from the core to the GPU rack.`} />
            <Link to="/reference/device-types" className="nl6-more">All device types and their data →</Link>
          </div>
          <div className="nl6-cats">
            {CATEGORIES.map((c) => (
              <div key={c.name} className="nl6-cat">
                <div className="nl6-cat__hd">
                  <span className="nl6-cat__t">{c.name}</span>
                  <span className="nl6-cat__count">{c.items.length} {c.items.length === 1 ? 'type' : 'types'}</span>
                </div>
                <ul className="nl6-cat__list">
                  {c.items.map((d) => (
                    <li key={d.n} className="nl6-cat__row">
                      <span className="nl6-cat__name">{d.n}</span>
                      {d.d && <span className="nl6-cat__detail">{d.d}</span>}
                    </li>
                  ))}
                </ul>
              </div>
            ))}
          </div>
        </div>
      </section>

      {/* Quick start. */}
      <section id="quickstart" className="nl6-sec" aria-labelledby="qs-title">
        <div className="nl6-wrap nl6-qs-grid">
          <div className="nl6-qs-text">
            <SectionHead
              eyebrow="QUICK START"
              id="qs-title"
              title="From zero to a running fleet."
              lead="Needs a Linux host with TUN. Pick Docker, a package, the source or NixOS; Ansible is in the docs too."
            />
            <div className="nl6-hero__ctas">
              <Link to="/getting-started/quick-start" className="nl6-btn nl6-btn--primary">Read the quick start</Link>
              <Link to="/getting-started/install-packages" className="nl6-btn">Install a package</Link>
            </div>
          </div>
          <QuickStartTabs tabs={tabs} />
        </div>
      </section>

      {/* Documentation. */}
      <section className="nl6-sec nl6-sec--alt" aria-labelledby="docs-title">
        <div className="nl6-wrap">
          <SectionHead eyebrow="DOCUMENTATION" id="docs-title" title="Find your way in." />
          <div className="nl6-docs">
            {DOCS.map((d) => (
              <div key={d.group} className="nl6-doc">
                <span className="nl6-doc__t">{d.group}</span>
                <span className="nl6-doc__b">{d.body}</span>
                <ul className="nl6-doc__links">
                  {d.links.map((l) => (
                    <li key={l.h}><Link to={l.h}>{l.t} →</Link></li>
                  ))}
                </ul>
              </div>
            ))}
          </div>
        </div>
      </section>
    </main>
  );
}
