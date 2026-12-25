---
sidebar_label: "E2E expected file"
description: "The expected.json file nl6-e2e writes: the sends of one run folded into events, periodic counts and failed sends, with the fleet state and scenario reports, and its JSON Schema."
---

# Expected file

`expected.json` says what a correct monitoring application must have received during one [`nl6-e2e`](./e2e-runner.md) run.
The runner builds it from the [send journal](./send-journal.md) of the run and predicts nothing.

```bash
nl6-e2e schema
```

The JSON Schema is also served at `https://nl6.eu/schemas/e2e-expected-1.json`, the schema's `$id`.
Generate types for your own language from it.

## Shape

Expected output, shortened from the runner's golden test output, which is built from a journal nl6 recorded.
There `events` holds three rows and one is shown here.
`state` and `scenarios` are left out:

```json
{
  "schema_version": "1.0.0",
  "run": {
    "nl6_version": "v1.2.3",
    "started_at": "2026-01-01T00:00:00.000Z",
    "ended_at": "2026-01-01T00:01:00.123Z",
    "test_file_sha256": "1bbe24d701bec29ee437ca31b35d75000e4b5b207756c05b219bf1167701b52f"
  },
  "events": [
    {
      "seq": 1,
      "time": "2026-01-01T00:00:00.000Z",
      "device": "127.0.0.1",
      "sys_name": "ne8000-sim",
      "protocol": "syslog",
      "collector": "127.0.0.1:0",
      "cause": "state-change",
      "outcome": "sent",
      "id": {
        "entry": "interface-down",
        "app_name": "IFMGR",
        "msgid": "LINKDOWN",
        "facility": 23,
        "severity": 3,
        "interfaces": [
          {"if_index": 3, "if_name": "100GE1/0/2", "admin_status": "up", "oper_status": "down"}
        ]
      }
    }
  ],
  "periodic": [
    {
      "device": "127.0.0.1",
      "protocol": "yang-push",
      "collector": "127.0.0.1:0",
      "cause": "periodic",
      "subscription_id": 8,
      "kind": "push-update",
      "count": 1,
      "first_sent_at": "2026-01-01T00:00:00.000Z",
      "last_sent_at": "2026-01-01T00:00:00.000Z"
    }
  ],
  "not_sent": []
}
```

All seven top-level members are always present.
An empty section is `[]`, never `null` or absent.
The file is indented with two spaces and ends with a newline.

## How rows are folded

Every journal row of the run lands in exactly one section, by its `outcome` and `cause`.

| Outcome | Cause | Section |
|---------|-------|---------|
| `send-failed` | any known cause | `not_sent` |
| `sent` | `state-change`, `on-demand` | `events` |
| `sent` | `periodic`, `background` | `periodic`, counted per group |

A row with any other cause or outcome fails the run, and no file is written.
A file that silently misses sends would be wrong without saying so.

## `schema_version`

The version of this format, `1.0.0`.
The major version is also in the schema URL: `e2e-expected-1.json`.
The schema accepts every `1.x.y` version, and it leaves every object open to fields it does not name.
So a file of a later minor version still validates against it.

The file follows the [evolution policy of the scenario report](./loadtest-report-schema.md#field--semver-evolution-policy):

- A new field or a new top-level member is backward-compatible.
  Tolerate unknown fields.
- Renaming or removing a field, or changing its type or meaning, is breaking.
  It raises the major version and the schema URL changes with it.
- A new value of `cause` or `outcome` raises the major version.
  A consumer that sorts rows by these values would otherwise miss rows without knowing it.

## `run`

Identifies the run.

| Field | Type | Description |
|-------|------|-------------|
| `nl6_version` | string | Version of the nl6 the run drove, from `GET /api/v1/version`. |
| `started_at` | string | Start of the run, RFC 3339 in UTC with milliseconds. |
| `ended_at` | string | End of the run, after the last step and the last journal read. Same format. |
| `test_file_sha256` | string | Hex SHA-256 of the test file bytes, as written. The values of its `${NAME}` variables are not part of it. |

The file covers the sends recorded up to `ended_at`.
`started_at` and `ended_at` are read from the clock of the host that runs `nl6-e2e`, and every row time from the clock of nl6.
When the two clocks differ, a row time can lie before `started_at` or after `ended_at`.
The devices keep sending until cleanup deletes them, after `ended_at`, so your application can hold sends the file does not list.
Sends caused by the teardown itself are not in the file either.
For example, with **`-topology-link-propagation`** deleting a device takes its link peers down, and their traps and syslog messages reach the collector.

## `events`

Sends that one cause produced: outcome `sent`, cause `state-change` or `on-demand`.
Each one must arrive exactly once, so a duplicate or a gap in what your application received is a failure of the application or the path.

Each element is a journal row with the fields this runner version knows.
An identity field that a newer nl6 adds is dropped, so use the `nl6-e2e` of the same release as nl6.
See [Row fields](./send-journal.md#row-fields) for `seq`, `time`, `device`, `sys_name`, `protocol`, `collector`, `cause`, `outcome` and `id`.
Rows are in `seq` order.

`seq` is record order.
It is exact within one YANG-Push device and approximate across devices and protocols.
Do not require your application to receive two devices' events in `seq` order.

## `periodic`

Sends a timer produced: outcome `sent`, cause `periodic` or `background`.
Only a count can be asserted for these, so the rows are folded into groups.

A group is the rows that share device, protocol, collector, cause and identity.
The identity is `entry` for trap and syslog, and `subscription_id` with `kind` for YANG-Push.

| Field | Type | Description |
|-------|------|-------------|
| `device` | string | Device IPv4. |
| `protocol` | string | `trap`, `syslog` or `yang-push`. |
| `collector` | string | Collector the sends went to, as the journal row gives it. |
| `cause` | string | `periodic` or `background`. |
| `entry` | string | Catalog entry of a trap or syslog group. Absent for YANG-Push. |
| `subscription_id` | integer | Subscription of a YANG-Push group. Absent for trap and syslog. |
| `kind` | string | `subscription-started` or `push-update` for a YANG-Push group. Absent for trap and syslog. |
| `count` | integer | Number of sends in the group, 1 or more. |
| `first_sent_at` | string | `time` of the group's first row, copied from the journal. |
| `last_sent_at` | string | `time` of the group's last row, copied from the journal. |

Compare a `count` as "at least".
The devices keep sending after `ended_at` until cleanup deletes them, so your application can hold more sends of a group than `count`.

Groups are sorted by device as a numeric IPv4 address, then protocol, collector, cause, entry, subscription ID and kind.
The same rows always give the same bytes.

## `not_sent`

Sends that failed on the wire, outcome `send-failed`, whatever their cause.
Your application cannot have received them.
Each element is a journal row with the fields this runner version knows, in `seq` order.

## `state`

The [fleet snapshot](./send-journal.md#read-the-fleet-snapshot) taken after the last step, unchanged.
It is the `data` member of `GET /api/v1/snapshot`: `taken_at`, `devices` and `links`.
Compare it with the inventory and interface states your application ended with.

## `scenarios`

The reports of the run's `scenario` steps, unchanged and in step order.
Each is a [load-test scenario report](./loadtest-report-schema.md).
`[]` when the test has no scenario step.

A scenario scheduler's own sends write no journal row, so they appear only in the report.
A `yang-push` scenario is different: it has no scheduler of its own and gates the devices' own schedule.
Its in-window pushes appear in `periodic` and are also counted in the scenario report.
Do not add the two.

## Match a collector against the file

`collector` differs in form between protocols.
Trap and syslog rows carry the resolved `ip:port`.
YANG-Push rows carry the `host:port` string as configured.
Write collectors in the test file as IP literals, such as `10.254.0.1:10100`, so the two forms agree.
