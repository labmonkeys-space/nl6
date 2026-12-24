---
sidebar_label: "Send journal"
description: "The opt-in record of every trap, syslog and YANG-Push send, the fleet state snapshot and the startup flags report that an end-to-end test reads next to its collector."
---

# Send journal, fleet snapshot and startup flags

Three read-only views tell a test what nl6 sent and what the fleet looks like.
Compare them with what your monitoring application received.

```
GET  /api/v1/journal     # what nl6 sent
POST /api/v1/journal     # start or stop recording
GET  /api/v1/snapshot    # the fleet and its interface states now
GET  /api/v1/flags       # the startup flags in force
```

The journal is off by default.
The snapshot and the flags report are always on.

## What the journal records

The journal holds one row per send of three exporters:

- SNMP traps and INFORMs.
- Syslog messages, on every transport (UDP, TCP and TLS).
- YANG-Push UDP-notif messages.

A row is written when the outcome of the write is known.
`sent` means the write reached the kernel, the meaning the status counters and the scenario ledger have.

The journal does not record:

- Sends from a load-test scenario's own scheduler. The scenario report counts them. A state-change or on-demand send inside a scenario window does write a row.
- Sends that a scenario gate or **`-fidelity`** held back. Nothing was sent.
- State changes under **`-fidelity`**, on a device that is not in a running scenario. Such a change sends no trap, no syslog message and no YANG-Push change update, so it writes no row. Periodic YANG-Push and background sends are held back too. On-demand trap and syslog fires are still sent and recorded.
- INFORM retransmissions and acknowledgements. The row is the origination.
- Flow export, gNMI and NETCONF notifications.
- Payload bytes.

The journal lives in memory and is lost on restart.

## Switch the journal on and off

```bash
curl -X POST http://localhost:8080/api/v1/journal \
  -H 'Content-Type: application/json' \
  -d '{"enabled": true}'
```

Expected output:

```json
{"success":true,"message":"Success","data":{"recording":true,"started_at":"2026-12-24T10:15:02Z","capacity":100000,"first_seq":0,"next_seq":1,"dropped_rows":0}}
```

- **`{"enabled": true}`** clears the rows and `dropped_rows` and starts recording. Sent while recording, it starts a new run.
- **`{"enabled": false}`** stops recording. The rows stay readable.
- `enabled` is required. An unknown key, a body over 4 KiB or content after the object is a `400`.
- `seq` never resets. A cursor from an earlier run never matches a row of a later one.

## Read the rows

```bash
curl 'http://localhost:8080/api/v1/journal?since=0&limit=100'
```

| Parameter | Type | Default | Description |
|-----------|------|---------|-------------|
| **`since`** | uint64 | `0` | Return rows with `seq` greater than this. Pass the last `seq` you read to poll for new rows. A negative value or a non-number is a `400`. |
| **`limit`** | int | `10000` | Most rows returned. Values above 10000 are capped. Zero, a negative value or a non-number is a `400`. |

Rows come oldest first.
The body is `{"success": true, "message": "Success", "data": {"header": {...}, "rows": [...]}}`.
`rows` is `[]` when there is nothing to return, never `null`.

### Header fields

| Field | Type | Description |
|-------|------|-------------|
| `recording` | bool | Whether rows are being recorded. |
| `started_at` | string | RFC 3339 time of the last start, second precision, UTC. Omitted before the first start. |
| `capacity` | int | Rows the journal keeps: 100000. |
| `first_seq` | uint64 | `seq` of the oldest kept row. `0` when the journal is empty. |
| `next_seq` | uint64 | `seq` the next row gets. |
| `dropped_rows` | uint64 | Rows lost to overflow since the last start. |

### Row fields

| Field | Type | Description |
|-------|------|-------------|
| `seq` | uint64 | Rises by one per row for the life of the process. |
| `time` | string | RFC 3339 time the row was written, millisecond precision, UTC. |
| `device` | string | Device IPv4. |
| `sys_name` | string | Device `sysName`. |
| `protocol` | string | `trap`, `syslog` or `yang-push`. |
| `collector` | string | Collector `host:port`. |
| `cause` | string | Why the send happened. See [Cause values](#cause-values). |
| `outcome` | string | `sent` or `send-failed`. |
| `id` | object | Identity fields of the send. See [Identity fields](#identity-fields). |

### Cause values

| Value | Protocols | Meaning |
|-------|-----------|---------|
| `state-change` | trap, syslog, yang-push | An interface state transition: a link trap, a link syslog message or a `push-change-update`. |
| `on-demand` | trap, syslog | `POST /api/v1/devices/{ip}/trap` or `POST /api/v1/devices/{ip}/syslog`. |
| `background` | trap, syslog | A send of the simulator-wide Poisson scheduler. |
| `periodic` | yang-push | A periodic `push-update`, or a subscription start message. |

### Outcome values

| Value | Meaning |
|-------|---------|
| `sent` | The write reached the kernel. |
| `send-failed` | The message failed to resolve or encode, the write was refused, or the exporter was closing. Nothing reached the kernel. |

### Identity fields

Fields that do not apply to the row's protocol are omitted.

| Field | Type | Protocols | Description |
|-------|------|-----------|-------------|
| `entry` | string | trap, syslog | Catalog entry name. |
| `trap_oid` | string | trap | `snmpTrapOID` of the entry. |
| `app_name` | string | syslog | APP-NAME as sent. Under RFC 3164 it is the TAG: sanitised and cut to 32 characters. |
| `msgid` | string | syslog | MSGID as sent. Omitted under RFC 3164, which has no MSGID. |
| `facility` | int | syslog | Facility number, 0 to 23. |
| `severity` | int | syslog | Severity number, 0 to 7. |
| `subscription_id` | uint32 | yang-push | Subscription ID. |
| `kind` | string | yang-push | `subscription-started`, `push-update` or `push-change-update`. |
| `message_id` | uint32 | yang-push | UDP-notif message ID, as in the message header. |
| `interfaces` | array | all | The interfaces the send names. See below. |

Each `interfaces` element:

| Field | Type | Description |
|-------|------|-------------|
| `if_index` | int | Interface ifIndex. |
| `if_name` | string | Interface name, the same name the snapshot gives the interface. |
| `admin_status` | string | Admin status the event reported. Omitted when the send carries no state event. |
| `oper_status` | string | Oper status the event reported. Omitted when the send carries no state event. |

Statuses use the IF-MIB names: `up`, `down`, `testing`, `unknown`, `dormant`, `notPresent`, `lowerLayerDown`.
The older interface-state endpoints spell them `UP`, `DOWN`, `LOWER_LAYER_DOWN`.

What each protocol puts in `id`:

- **Trap.** `entry` and `trap_oid`. A link trap from a state change adds one `interfaces` element with both statuses. A send that names an interface without a state event lists it with no statuses. An optical alarm names no interface.
- **Syslog.** `entry`, `app_name`, `msgid`, `facility` and `severity`, plus `interfaces` as for traps. A row for a message that failed to resolve carries `entry` only. A row for a message that failed to encode keeps the identity fields as the encoder would have written them.
- **YANG-Push.** `subscription_id`, `kind` and `message_id`. A `push-change-update` lists every interface it carries, because one dampened update can carry several. A paged `push-update` is one row per message, so several rows share one `subscription_id`. `6wind_vrouter` sends no `push-change-update`.

### Capacity and dropped rows

The journal keeps 100000 rows.
At capacity the oldest row goes and `dropped_rows` rises by one.
A `since` below `first_seq` returns the oldest rows that remain.
Compare `dropped_rows` and `first_seq` with your cursor to see the gap.
Treat a run with `dropped_rows` above zero as incomplete.

## Read the fleet snapshot

```bash
curl http://localhost:8080/api/v1/snapshot
```

Expected output:

```json
{
  "taken_at": "2026-12-24T10:15:09.412Z",
  "devices": [
    {
      "ip": "10.42.0.1",
      "sys_name": "core-rtr-01",
      "sys_location": "Lab rack 4",
      "device_type": "Huawei",
      "resource": "huawei_ne8000",
      "interfaces": [
        {"if_index": 3, "if_name": "100GE1/0/2", "admin_status": "up", "oper_status": "down"}
      ]
    }
  ],
  "links": []
}
```

The body is not wrapped in `data`.

| Field | Type | Description |
|-------|------|-------------|
| `taken_at` | string | RFC 3339 time of the snapshot, millisecond precision, UTC. |
| `devices` | array | Running devices in ascending numeric IP order. Stopped devices are left out. `[]` for an empty fleet. |
| `links` | array | Topology links as `{"a": {"ip", "ifindex"}, "b": {"ip", "ifindex"}}`, in the order they were added. `[]` when there are none. |

Each `devices` element:

| Field | Type | Description |
|-------|------|-------------|
| `ip` | string | Device IPv4. |
| `sys_name` | string | Device `sysName`. |
| `sys_location` | string | Device `sysLocation`. |
| `device_type` | string | Human-readable device type label. |
| `resource` | string | Resource directory name, as the Prometheus SD label `__meta_nl6_resource`. |
| `interfaces` | array | Interfaces in ascending `if_index`, with `if_index`, `if_name`, `admin_status` and the derived `oper_status`. `[]` for a device without an interface state engine. |

The snapshot carries no credentials.

## Read the startup flags

```bash
curl http://localhost:8080/api/v1/flags
```

Expected output (shortened):

```json
{"flags":{"auto-count":"0","fidelity":"false","port":"8080","syslog-format":"5424","trap-mode":"trap"}}
```

`flags` maps each flag name, without the leading dash, to its value in force, set or defaulted.
The body is not wrapped in `data`.

A flag that carries a credential is never reported, set or not:

- **`-profiling-pyroscope-basic-auth`**
- **`-profiling-pyroscope-tenant`**
- **`-snmp-write-community`**
- **`-trap-community`**
- **`-trap-snmpv3-password`**
- **`-trap-snmpv3-priv-password`**
- **`-trap-snmpv3-user`**

A path to a key, a certificate or a CA file is reported.
The file is not read.
Reporting is default-deny: a flag nl6 does not list as reportable is left out.

## Take an interface down and read the three rows

1. Create one device that sends traps, syslog and YANG-Push. YANG-Push needs **`-netconf-enable`** for the collector to fetch the YANG library.

   ```bash
   curl -X POST http://localhost:8080/api/v1/devices \
     -H 'Content-Type: application/json' \
     -d '{
       "start_ip": "10.42.0.1",
       "device_count": 1,
       "resource_file": "huawei_ne8000.json",
       "traps": {"collector": "10.254.0.1:162"},
       "syslog": {"collector": "10.254.0.1:514"},
       "yang_push": {"collector": "10.254.0.1:10000"}
     }'
   ```

2. Start the journal.

   ```bash
   curl -X POST http://localhost:8080/api/v1/journal \
     -H 'Content-Type: application/json' \
     -d '{"enabled": true}'
   ```

3. Take interface 3 down.

   ```bash
   curl -X POST http://localhost:8080/api/v1/devices/10.42.0.1/interfaces/3/oper-status \
     -H 'Content-Type: application/json' \
     -d '{"status":"DOWN"}'
   ```

4. Read the rows. Background traps and syslog messages and periodic YANG-Push updates add rows of their own. Pick the three rows out by `cause` `state-change` and the interface. Do not start nl6 with **`-fidelity`** for this: it also silences the state-change sends.

   ```bash
   curl 'http://localhost:8080/api/v1/journal?since=0'
   ```

   Expected output (`data.rows`, shortened):

   ```json
   [
     {"seq": 1, "protocol": "trap", "cause": "state-change", "outcome": "sent",
      "id": {"entry": "linkDown", "trap_oid": "1.3.6.1.6.3.1.1.5.3",
             "interfaces": [{"if_index": 3, "if_name": "100GE1/0/2", "admin_status": "up", "oper_status": "down"}]}},
     {"seq": 2, "protocol": "syslog", "cause": "state-change", "outcome": "sent",
      "id": {"entry": "interface-down", "app_name": "IFMGR", "msgid": "LINKDOWN", "facility": 23, "severity": 3,
             "interfaces": [{"if_index": 3, "if_name": "100GE1/0/2", "admin_status": "up", "oper_status": "down"}]}},
     {"seq": 3, "protocol": "yang-push", "cause": "state-change", "outcome": "sent",
      "id": {"subscription_id": 11, "kind": "push-change-update", "message_id": 6,
             "interfaces": [{"if_index": 3, "if_name": "100GE1/0/2", "admin_status": "up", "oper_status": "down"}]}}
   ]
   ```

   The trap and syslog rows exist when the oper-status POST returns.
   The YANG-Push row follows from the exporter's own goroutine, so poll with `since` until it arrives.

5. Check the snapshot shows the same interface down under the same name.

   ```bash
   curl http://localhost:8080/api/v1/snapshot
   ```

   Expected output: `if_index` 3 of `10.42.0.1` with `"if_name": "100GE1/0/2"` and `"oper_status": "down"`.
