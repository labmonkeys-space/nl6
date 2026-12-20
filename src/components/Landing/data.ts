/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

// Content tables for the nl6 landing page.
// Kept as a plain module so it's cheap to tweak without touching components.

export type Feature = { icon: string; title: string; body: string };
// One device type: its name and, where the docs give one, a detail (ports,
// GPUs, OS release). The ports are the Ports column of device-types.md.
export type DeviceType = { n: string; d?: string };
export type Category = { name: string; items: DeviceType[] };
export type DocGroup = { group: string; body: string; links: { t: string; h: string }[] };
export type TerminalLine =
  | { k: 'cmd' | 'out'; text: string }
  | { k: 'bar'; text: string }
  | { k: 'blank' };

export const CATEGORIES: Category[] = [
  { name: 'Core Routers', items: [
    { n: 'Cisco ASR9K', d: '48 ports' },
    { n: 'Cisco ASR 9902', d: '50 ports' },
    { n: 'Cisco CRS-X', d: '144 ports' },
    { n: 'Huawei NE8000', d: '96 ports' },
    { n: 'Nokia 7750 SR-12', d: '72 ports' },
    { n: 'Juniper MX960', d: '80 ports' },
    { n: 'Juniper MX10004', d: '80 ports' },
  ] },
  { name: 'Edge Routers', items: [
    { n: 'Juniper MX240', d: '24 ports' },
    { n: 'NEC IX3315', d: '48 ports' },
    { n: '6WIND vRouter', d: '11 ports' },
  ] },
  { name: 'DC Switches', items: [
    { n: 'Cisco Nexus 9500', d: '64 ports' },
    { n: 'Arista 7280R3', d: '32 ports' },
  ] },
  { name: 'Campus Switches', items: [
    { n: 'Cisco Catalyst 9500', d: '52 ports' },
    { n: 'Extreme VSP4450', d: '48 ports' },
    { n: 'D-Link DGS-3630', d: '52 ports' },
    { n: 'Cisco IOS', d: '4 ports' },
  ] },
  { name: 'Firewalls', items: [
    { n: 'Palo Alto PA-3220', d: '16 ports' },
    { n: 'Fortinet FortiGate-600E', d: '20 ports' },
    { n: 'SonicWall NSa 6700', d: '16 ports' },
    { n: 'Check Point 15600', d: '24 ports' },
  ] },
  { name: 'Servers', items: [
    { n: 'Dell PowerEdge R750', d: '4 ports' },
    { n: 'HPE ProLiant DL380', d: '4 ports' },
    { n: 'IBM Power S922', d: '4 ports' },
    { n: 'Linux Server', d: '3 ports · Ubuntu 24.04' },
  ] },
  { name: 'GPU Servers', items: [
    { n: 'NVIDIA DGX-A100', d: '8 GPUs × 80 GB' },
    { n: 'NVIDIA DGX-H100', d: '8 GPUs × 80 GB' },
    { n: 'NVIDIA HGX-H200', d: '8 GPUs × 141 GB' },
  ] },
  { name: 'Storage', items: [
    { n: 'AWS S3' },
    { n: 'Pure Storage FlashArray' },
    { n: 'NetApp ONTAP' },
    { n: 'Dell EMC Unity' },
  ] },
  { name: 'Optical', items: [
    { n: 'Ciena Waveserver 5', d: '2 × WaveLogic 5 Extreme' },
  ] },
];

// Derived from CATEGORIES so the counts cannot drift from the list.
export const TYPE_COUNT = CATEGORIES.reduce((n, c) => n + c.items.length, 0);
export const CATEGORY_COUNT = CATEGORIES.length;

// One link state, read by every protocol. Each row names a surface and what
// it carries when an interface goes down. `ask` marks a stream the tool
// subscribed to (gNMI dial-in, NETCONF), `send` a push nl6 starts; the claims are checked against the
// docs: trap versions (snmp-traps.md), syslog formats (syslog-export.md),
// gNMI ON_CHANGE (gnmi.md), NETCONF link events on the IOS XE and Junos
// dialects only (netconf.md), YANG-Push on-change subscription on
// huawei_ne8000 only (yang-push-udp-notif.md).
export type Surface = { name: string; dir: 'ask' | 'send'; carries: string };
export const SURFACES: Surface[] = [
  { name: 'SNMP poll', dir: 'ask',  carries: 'IF-MIB::ifOperStatus = down(2)' },
  { name: 'Trap',      dir: 'send', carries: 'linkDown · v1, v2c, v3 or INFORM' },
  { name: 'Syslog',    dir: 'send', carries: 'interface down · RFC 5424 or 3164 · UDP, TCP or TLS' },
  { name: 'gNMI',      dir: 'ask',  carries: 'ON_CHANGE …/state/oper-status DOWN' },
  { name: 'NETCONF',   dir: 'ask',  carries: 'notification · IOS XE and Junos dialects' },
  { name: 'YANG-Push', dir: 'send', carries: 'on-change · /ietf-interfaces:interfaces/interface · huawei_ne8000' },
];

// The four steps of a load-test scenario, after the lifecycle in ops/loadtest-scenarios.md.
export type Step = { n: string; title: string; body: string };
export const LOADTEST_STEPS: Step[] = [
  { n: '01', title: 'Submit',    body: 'Pick one of eight push protocols, a rate, a window and the devices taking part.' },
  { n: '02', title: 'Arm and run', body: 'Arming silences the participants\' background traffic on the scenario\'s protocol, and the window carries the scenario\'s own. With fidelity mode on, every other autonomous push stays silent too.' },
  { n: '03', title: 'Report',    body: 'Every record lands in one bucket: in window, drain, send failure, dropped or suppressed before the window. In-window sends are split into time slices. As JSON and an HTML report.' },
  { n: '04', title: 'Reconcile', body: 'nl6-reconcile joins the report with what your monitor received and names the gap.' },
];

// Protocols, split by direction: green is what nl6 sends, blue what your tools
// ask. NETCONF call home is an ask: the device opens the connection, the client
// runs the session.
export const ASKED: string[] = [
  'SNMP v1 / v2c / v3 + SET', 'SSH with VT100', 'HTTPS REST (storage, GPU)', 'gNMI dial-in',
  'NETCONF over SSH and TLS', 'NETCONF call home', 'LLDP topology',
];
export const SENT: string[] = [
  'NetFlow v5 / v9', 'IPFIX + NBAR2', 'SNMP traps and informs', 'Syslog UDP / TCP / TLS',
  'gNMI dial-out', 'YANG-Push UDP-notif',
];
export const EXPERIMENTAL: string[] = ['sFlow v5 (synthetic)'];

// The rest of what the page listed before, kept as short cards.
export const EXTRAS: Feature[] = [
  { icon: 'gpu',    title: 'GPU simulation', body: 'NVIDIA DGX-A100 / H100 / HGX-H200 with per-GPU SNMP metrics modelled on DCGM: utilization, VRAM, temperature, power, fan, SM and memory clocks.' },
  { icon: 'metric', title: 'Dynamic metrics', body: 'CPU, memory and temperature cycle through a 100-point curve, and the IF-MIB octet, unicast, multicast and broadcast counters move. Error and discard counters move too under a typical, degraded or failing error scenario.' },
  { icon: 'isol',   title: 'Namespace isolation', body: 'By default every device runs in the dedicated nl6sim network namespace, with its own TUN interface and IP.' },
  { icon: 'proto',  title: 'Discovery', body: 'Prometheus HTTP service discovery and opt-in DNS names for the fleet, plus a web console and a REST API to drive it.' },
];

// One entry per sidebar section: a few key pages plus the section's generated
// index page (sidebars.ts), so a new page is reachable without an edit here.
export const DOCS: DocGroup[] = [
  { group: 'Getting Started', body: 'Install from a package, Ansible or Docker, then start a fleet, resolve it with DNS and enable SNMP SET.', links: [
    { t: 'Quick start',      h: '/getting-started/quick-start' },
    { t: 'Install packages', h: '/getting-started/install-packages' },
    { t: 'Docker',           h: '/getting-started/docker' },
    { t: 'All Getting Started pages', h: '/getting-started' },
  ]},
  { group: 'Ops', body: 'Scale to 30k devices, tune the nl6sim namespace, troubleshoot, profile, and run exports and load tests.', links: [
    { t: 'Scaling',          h: '/ops/scaling' },
    { t: 'Troubleshooting',  h: '/ops/troubleshooting' },
    { t: 'Load-test scenarios', h: '/ops/loadtest-scenarios' },
    { t: 'All Ops pages',    h: '/ops' },
  ]},
  { group: 'Reference', body: 'CLI flags, REST API, device data, SNMP, gNMI, NETCONF, export wire formats, optical, discovery and GPU simulation.', links: [
    { t: 'CLI flags',        h: '/reference/cli-flags' },
    { t: 'Web API',          h: '/reference/web-api' },
    { t: 'Device types',     h: '/reference/device-types' },
    { t: 'GPU simulation',   h: '/reference/gpu' },
    { t: 'All Reference pages', h: '/reference' },
  ]},
  { group: 'Explanation', body: 'Why it is built this way: architecture, Kubernetes, SNMP data fidelity, collector ceilings.', links: [
    { t: 'Architecture',     h: '/explanation/architecture' },
    { t: 'All Explanation pages', h: '/explanation' },
  ]},
];

// Captured from a 100-device fleet started with -auto-start-ip 10.0.0.1
// -auto-count 100 and an IPFIX collector; device 10.0.0.1 runs the default
// asr9k profile. sysUpTime, sysName, sysLocation and the counters are live
// values, so another run shows others.
export const TERMINAL_SCRIPT: TerminalLine[] = [
  { k: 'cmd', text: 'snmpwalk -v2c -c public 10.0.0.1 system' },
  { k: 'out', text: 'SNMPv2-MIB::sysDescr.0 = STRING: Cisco IOS XR Software, ASR9K Series, Version 7.5.2' },
  { k: 'out', text: 'SNMPv2-MIB::sysObjectID.0 = OID: SNMPv2-SMI::enterprises.9.1.1017' },
  { k: 'out', text: 'DISMAN-EVENT-MIB::sysUpTimeInstance = Timeticks: (2383) 0:00:23.83' },
  { k: 'out', text: 'SNMPv2-MIB::sysContact.0 = STRING: Network Operations Center <noc@company.com>' },
  { k: 'out', text: 'SNMPv2-MIB::sysName.0 = STRING: shark-26' },
  { k: 'out', text: 'SNMPv2-MIB::sysLocation.0 = STRING: Spalding, Lincolnshire, United Kingdom' },
  { k: 'out', text: 'SNMPv2-MIB::sysServices.0 = INTEGER: 72' },
  { k: 'blank' },
  { k: 'cmd', text: 'snmpbulkwalk -v2c -c public 10.0.0.1 ifHCInOctets | head -3' },
  { k: 'out', text: 'IF-MIB::ifHCInOctets.1 = Counter64: 8877786279697' },
  { k: 'out', text: 'IF-MIB::ifHCInOctets.2 = Counter64: 86628934306312' },
  { k: 'out', text: 'IF-MIB::ifHCInOctets.3 = Counter64: 87523390406647' },
  { k: 'blank' },
  { k: 'cmd', text: 'curl -s http://localhost:8080/api/v1/flows/status | jq -c \'.data | {devices_exporting, protocol: .collectors[0].protocol}\'' },
  { k: 'out', text: '{"devices_exporting":100,"protocol":"ipfix"}' },
];
