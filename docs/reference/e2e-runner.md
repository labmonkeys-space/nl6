---
sidebar_label: "E2E runner"
description: "nl6-e2e drives a running nl6 from a YAML test file, waits on the send journal and writes expected.json: what a correct monitoring application must have received."
---

# nl6-e2e test runner

`nl6-e2e` drives a running nl6 over the REST API from a declarative YAML test file.
It creates the fleet, runs the steps and blocks on the [send journal](./send-journal.md) instead of sleeping.
At the end it writes `expected.json`, which says what a correct monitoring application must have received, and it never judges the application itself.

```bash
nl6-e2e run test.yml --nl6 http://127.0.0.1:8080 --out expected.json
```

The runner does not start nl6.
It runs where your own commands run, on a laptop or a CI runner, never inside the nl6 container.
The format of `expected.json` is in [Expected file](./e2e-expected.md).

## Install

Download the binary for your platform from the [releases](https://github.com/labmonkeys-space/nl6/releases).

| OS | Architecture | File |
|----|--------------|------|
| Linux | amd64 | `nl6-e2e-linux-amd64` |
| Linux | arm64 | `nl6-e2e-linux-arm64` |
| macOS | amd64 | `nl6-e2e-darwin-amd64` |
| macOS | arm64 | `nl6-e2e-darwin-arm64` |

There is no Windows binary: a `run` step executes through `sh -c`.
The macOS binary drives an nl6 that runs in Docker, because nl6 itself needs Linux.

1. Download the binary, the checksums file and its signature bundle.

   ```bash
   BASE=https://github.com/labmonkeys-space/nl6/releases/latest/download
   curl -fsSLO "$BASE/nl6-e2e-linux-amd64"
   curl -fsSLO "$BASE/checksums.txt"
   curl -fsSLO "$BASE/checksums.txt.cosign.bundle"
   ```

2. Verify the signature of the checksums file, then the binary against it.

   ```bash
   cosign verify-blob checksums.txt \
     --bundle checksums.txt.cosign.bundle \
     --certificate-identity-regexp '^https://github.com/labmonkeys-space/nl6/.github/workflows/release.yml@refs/tags/v.*$' \
     --certificate-oidc-issuer https://token.actions.githubusercontent.com
   sha256sum --ignore-missing -c checksums.txt
   ```

   `cosign` prints `Verified OK` and `sha256sum` prints `nl6-e2e-linux-amd64: OK`.
   On macOS use `shasum -a 256 --ignore-missing -c checksums.txt`.

3. Put the binary on your `PATH`.

   ```bash
   chmod +x nl6-e2e-linux-amd64
   sudo mv nl6-e2e-linux-amd64 /usr/local/bin/nl6-e2e
   ```

The release also carries `nl6-e2e.sbom.spdx.json`, the SBOM of the runner.

### In GitHub Actions

The `setup-nl6-e2e` action installs one release of the runner on a Linux or macOS runner.
It checks the binary against `checksums.txt`, verifies that the release workflow of nl6 built it from that tag, and puts `nl6-e2e` on the `PATH` of the later steps.
A failed check fails the job.
The download needs no token.
The build is verified with `cosign` where the runner has it, and with `gh` otherwise.

```yaml
- uses: labmonkeys-space/nl6@<commit SHA>  # v0.43.0
  with:
    version: v0.43.0
- run: nl6-e2e run test.yml --out expected.json
```

> **With v0.43.0 this example fails.** Write `labmonkeys-space/nl6/.github/actions/setup-nl6-e2e@<commit SHA>` in `uses:` instead, because the commit of v0.43.0 has no action at the repository root.
> Drop the path suffix when you move to a later release.

| Input | Default | Description |
|-------|---------|-------------|
| **`version`** | required | Release tag of nl6 to install `nl6-e2e` from. There is no `latest`. |
| **`token`** | the job's token | Token that reads the attestation. Used only where `gh` verifies the build. |

The output **`version`** is what the installed `nl6-e2e -version` prints.

Pin the action to the commit of the release tag you name in **`version`**.
Dependabot updates the commit and its comment, but not the **`version`** input, so change both together.
The action does not start nl6: start it in your own stack, with the flags `nl6-e2e flags` prints.

### In Forgejo Actions

The same action runs on a Forgejo runner.
Name it by its full URL, because it lives on GitHub:

```yaml
- uses: https://github.com/labmonkeys-space/nl6@<commit SHA>  # v0.43.0
  with:
    version: v0.43.0
- run: nl6-e2e run test.yml --out expected.json
```

> With v0.43.0, write `https://github.com/labmonkeys-space/nl6/.github/actions/setup-nl6-e2e@<commit SHA>` in `uses:` instead.

The runner image needs `curl` and `cosign`.
No GitHub token is needed: the release is public, and `cosign` verifies the signature of `checksums.txt` against the release workflow of nl6 at that tag.
An image with neither `cosign` nor `gh` fails the step.
`cosign` fetches the Sigstore trust root, so the job needs network access to Sigstore as well as to GitHub.
The check was run with `cosign` 3.1.7.

The action installs the runner only.
A job that also starts nl6 on the runner needs more than the default configuration gives:

| Forgejo runner | nl6 |
|----------------|-----|
| Docker mode, default configuration | Starts and reports its devices, but no device is reachable: the job has no `/dev/net/tun`, no `CAP_NET_ADMIN` and no `CAP_SYS_ADMIN`. |
| Docker mode, `container.privileged: true` | Works. |
| LXC or host mode | Untested. |

This section has not been run on a Forgejo runner yet.
The install script is tested with stub tools, and the runner table comes from a run of nl6 v0.40.2.

To build from source, run **`make e2e`** in the repository.
It writes `go/nl6-e2e` for Linux amd64.
Set `GOOS` and `GOARCH` for another platform, for example `make e2e GOOS=darwin GOARCH=arm64`.

**`nl6-e2e -version`** prints the version, stamped from the release tag.
A build from source without a tag prints `dev`.

## Write a test file

```yaml
version: 1
nl6:                                   # how nl6 must be started for this test
  flags: [-netconf-enable]
  authorized_keys: keys/id_ed25519.pub # relative to this file
fleet:
  devices:                             # each item is one POST /api/v1/devices body
    - start_ip: 10.42.0.1
      device_count: 3
      resource_file: huawei_ne8000.json
      yang_push: {collector: 10.254.0.1:10100}
  links:                               # the links array of POST /api/v1/topology
    - a: {ip: 10.42.0.1, ifindex: 3}
      b: {ip: 10.42.0.2, ifindex: 3}
steps:
  - run: docker compose up -d --wait netcalyx
  - wait:
      sent: {protocol: yang-push, kind: subscription-started, count: 3, each_device: true}
      timeout: 60s
  - interface: {device: 10.42.0.1, ifindex: 3, oper: down}
  - wait:
      sent: {protocol: yang-push, kind: push-change-update, device: 10.42.0.1, count: 1}
      timeout: 30s
  - settle: 5s                         # keep recording, catches duplicates
```

The file is decoded strictly.
An unknown key, a second YAML document after `---` or a step with two kinds is an error.
A step kind with no value, such as a bare `settle:`, is an error too, except `yangpush-reset`.
A YAML syntax error, or a bad key or value outside `steps`, stops the load before the steps are read, and names its line.
Otherwise every step that fails to decode is reported, each with its path.
When every step decodes, every validation problem in the file is reported at once:

```text
nl6-e2e: bad.yml: version: must be 1, got 2
fleet.devices: at least one device block is required
steps[0]: exactly one step kind is required, got 2
steps[0].settle: must be positive, got 0s
steps[1].wait.timeout: required and positive
steps[1].wait.sent.protocol: must be trap, syslog or yang-push, got "snmp"
steps[1].wait.sent.count: must be at least 1, got 0
```

A duration is a Go duration string: `500ms`, `5s`, `2m`, `1h30m`.

### Top-level keys

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| **`version`** | int | required | Format of the file. Must be `1`. |
| **`nl6`** | object | empty | How nl6 must be started. See [`nl6`](#nl6). |
| **`before_fleet`** | list | `[]` | Commands to run before the first device exists. See [`before_fleet`](#before_fleet). |
| **`fleet`** | object | required | Devices and links to create. See [`fleet`](#fleet). |
| **`steps`** | list | required | At least one step. See [Steps](#steps). |

### `nl6`

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| **`flags`** | list of strings | `[]` | Flags nl6 must have been started with. |
| **`authorized_keys`** | string | empty | Path of the OpenSSH public key file that nl6 gets as **`-netconf-authorized-keys`**. A relative path is relative to the test file. |

The runner cannot set flags on a running nl6.
`nl6-e2e flags` prints them for whoever starts nl6, and `run` checks them before it changes anything.

Each flag follows these rules:

- It starts with a dash: `-netconf-enable` or `--netconf-enable`.
- A flag with a value is written **`-name=value`**, for example `-trap-interval=5s`.
  A bare `-name` means the boolean `true`.
  `-trap-interval 5s` with a space is an error.
- A flag is listed once.
- **`authorized_keys`** and **`-netconf-authorized-keys`** in `flags` are mutually exclusive.
- The value must equal what nl6 reports in [`GET /api/v1/flags`](./send-journal.md#read-the-startup-flags).
  A duration and a boolean compare by value, so `-syslog-interval=1m` matches the `1m0s` nl6 reports and `-trap-interval=5000ms` matches `5s`.
  A bare number matches a duration as seconds, so `-flow-active-timeout=30` matches the `30s` nl6 reports.
  Any other value compares character for character.
- A flag that carries a credential, such as **`-trap-community`**, is never reported, so a test file cannot require it.

For `authorized_keys` the runner checks only that **`-netconf-authorized-keys`** is set, not which file it names, because the starter mounts the file.

### `before_fleet`

A list of [`run`](#run) steps, and only those, because every other kind needs a device.
The runner executes them in file order after the journal has started and before it creates the first device.
Use it to start a collector that must see the first sends of every device.

```yaml
before_fleet:
  - run: docker compose up -d --wait netcalyx
fleet:
  devices:
    - start_ip: 10.42.0.1
      device_count: 3
      resource_file: huawei_ne8000.json
      yang_push: {collector: 10.254.0.1:10100}
```

Each entry takes both forms of a `run` step, with the same timeout, output and exit code rules.
A command that fails ends the run before any device is created, and [cleanup](#clean-up-after-a-run) still runs.
The log names it `before_fleet N (run)`.

### `fleet`

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| **`devices`** | list of objects | required | Each item is one request body of [`POST /api/v1/devices`](./web-api.md#create-devices), posted unchanged and in file order. At least one item. |
| **`links`** | list of objects | `[]` | Topology links in the shape `POST /api/v1/topology` takes (see [LLDP topology](./lldp-topology.md)), posted once after the devices. |

A device POST that collides with another batch in progress (`409` with `Retry-After`) waits as nl6 asks and tries again.
The retries share one budget of 5 minutes for the whole fleet.
A `409` without `Retry-After`, such as a frozen fleet or a `sys_name` already in use, fails the run at once.
A batch that nl6 accepted but did not start in full fails the run.
nl6 answers a device POST when the whole batch is done, so the runner waits up to 10 minutes for each answer.

### Variables

A value may hold **`${NAME}`**, which the runner replaces with the environment variable `NAME` when it loads the file.
Use it for addresses and ports that your stack already keeps in one place.

```yaml
fleet:
  devices:
    - start_ip: ${E2E_ROUTER_IP}
      device_count: 1
      yang_push: {collector: "${E2E_LISTENER_IP}:${E2E_LISTENER_PORT}"}
steps:
  - interface:
      device: ${E2E_ROUTER_IP}
      ifindex: ${E2E_PORT}
      oper: down
```

- A variable that is not set, or is empty, is an error that names it and its line.
  An empty device or collector would otherwise select every device.
- The result is a string, with one exception.
  A value that is one reference, written without quotes, becomes a number when the variable holds a decimal integer, so `ifindex: ${E2E_PORT}` is an integer.
  `010`, `true` and `1.5` stay strings, and so does a quoted value.
- Inside `{...}` or `[...]` YAML reads an unquoted brace as syntax, so quote the reference there.
  Where the value must be a number, add the tag: `{device_count: !!int "${E2E_COUNT}"}`.
- Keys are not expanded.
- The command of a `run` step is not expanded, in `steps` and in `before_fleet`. The shell expands it, from the same environment.
  The `timeout` of a `run` step is expanded.
- **`$${NAME}`** stands for the text `${NAME}`.

`nl6-e2e flags` expands variables too, so it needs the same environment as `run`.

### Steps

Each step is a mapping with exactly one of these keys.

| Kind | Action | Does |
|------|--------|------|
| [`run`](#run) | no | Runs a shell command of yours. |
| [`wait`](#wait) | no | Blocks until the journal holds matching sends. |
| [`interface`](#interface) | yes | Sets the oper or admin status of one interface. |
| [`trap`](#trap-and-syslog) | yes | Fires one trap catalog entry from one device. |
| [`syslog`](#trap-and-syslog) | yes | Fires one syslog catalog entry from one device. |
| [`yangpush-reset`](#yangpush-reset) | yes | Makes YANG-Push devices send their start burst again. |
| [`scenario`](#scenario) | yes | Runs a load-test scenario and keeps its report. |
| [`settle`](#settle) | no | Keeps recording for a duration. |

An action moves the point that later waits count from.
See [Wait for sends](#wait-for-sends).

#### `run`

```yaml
- run: docker compose up -d --wait netcalyx
- run: {command: ./check-collector.sh, timeout: 2m}
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| **`command`** | string | required | Shell command, run with `sh -c` in the directory of the test file. The bare-string form sets only this key. |
| **`timeout`** | duration | `10m` | Time the command may take. |

- Every line the command writes to stdout or stderr is copied to the runner's stderr with the prefix `  | `.
- A non-zero exit fails the run with `command exited with code N`.
- At the timeout, or when the run is interrupted, the whole process group of the command gets `SIGTERM`, then `SIGKILL` 5 seconds later.
  A process that is still there 2 seconds after `SIGKILL`, for example one stuck in uninterruptible sleep, is left behind.
  The runner logs `process group N still has processes` and goes on.
  The exception is the shell itself, or the command it replaced itself with: the runner waits for that process without a limit.
- A command that exits, with any exit code, may leave background processes running, for example a collector it started.
  The runner logs `the command left processes running in process group N` and leaves them.
  Cleanup does not stop them.
  Redirect the output of such a process, as in `./collector >collector.log 2>&1 &`.
  The runner stops reading the command's output 2 seconds after the shell exits, and a process that still writes to it then gets `SIGPIPE`.

#### `wait`

```yaml
- wait:
    sent: {protocol: trap, entry: linkDown, device: 10.42.0.1}
    timeout: 30s
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| **`sent`** | object | required | Which sends to count. See below. |
| **`timeout`** | duration | required | Time to wait before the step fails. |

Keys of `sent`:

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| **`protocol`** | string | required | `trap`, `syslog` or `yang-push`. |
| **`kind`** | string | any | YANG-Push kind: `subscription-started`, `push-update` or `push-change-update`. Only with `yang-push`. |
| **`subscription_id`** | int | any | ID of one YANG-Push subscription, as the journal row reports it. Only with `yang-push`. |
| **`entry`** | string | any | Catalog entry name. Only with `trap` or `syslog`. |
| **`device`** | string | any | Device IPv4. Mutually exclusive with `each_device`. |
| **`count`** | int | `1` | At least this many matching sends. Must be 1 or more. |
| **`each_device`** | bool | `false` | Apply `count` to every device that exports `protocol`, read from `GET /api/v1/devices`. Without it the count is fleet-wide. |
| **`attempted`** | bool | `false` | Also count sends with outcome `send-failed`. |

The values match the journal row fields of the same name.
See [Row fields](./send-journal.md#row-fields).

#### `interface`

```yaml
- interface: {device: 10.42.0.1, ifindex: 3, oper: down, duration: 30s}
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| **`device`** | string | required | Device IPv4. |
| **`ifindex`** | int | required | Interface ifIndex, 1 or more. |
| **`oper`** | string | none | Link state: `up`, `down` or `testing`. |
| **`admin`** | string | none | Admin status: `up`, `down` or `testing`. |
| **`duration`** | duration | none | When set, nl6 restores the previous state after it. |

At least one of `oper` and `admin` is required.
With both, the runner posts `oper` first, then `admin`.
The step calls the endpoints described in [Interface state engine](./interface-state.md#rest-control-plane).

#### `trap` and `syslog`

```yaml
- trap: {device: 10.42.0.1, name: linkDown, overrides: {IfIndex: "3"}}
- syslog: {device: 10.42.0.1, name: interface-down}
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| **`device`** | string | required | Device IPv4. |
| **`name`** | string | required | Catalog entry to fire. |
| **`overrides`** | map of strings | none | Template fields to replace, such as `IfIndex` or `IfName`. Sent as `varbindOverrides` for a trap and `templateOverrides` for syslog. |

See [SNMP traps](./snmp-traps.md) and [Syslog export](./syslog-export.md) for the catalogs and the template fields.

#### `yangpush-reset`

```yaml
- yangpush-reset: {collector: 10.254.0.1:10100}
- yangpush-reset:
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| **`collector`** | string | every streaming device | Reset only the devices that stream to this `host:port`. |

A bare `yangpush-reset:` with no value, or `{}`, resets every streaming device.
The runner logs what nl6 answered, as in `yangpush-reset: 3 devices reset, 0 deferred`.
A collector that no device streams to resets nothing, and the log shows `0 devices reset`.
A deferred device sends its burst later, once it may speak again.
See [YANG-Push over UDP-notif](./yang-push-udp-notif.md#reset).

#### `scenario`

```yaml
- scenario:
    participants: ["10.42.0.1", "10.42.0.2"]
    protocol: syslog
    rate: 10
    window: 30s
    seed: 42
    timeout: 5m
```

Every key except `timeout` is the request body of [`POST /api/v1/scenarios`](./loadtest-api.md#post-apiv1scenarios-submit), sent unchanged.

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| **`timeout`** | duration | `15m` | Time from start until the scenario reaches a terminal phase. The runner's own key, not sent to nl6. |

The runner submits, arms and starts the scenario, then reads its phase once a second.
After the arm it logs `scenario ID: armed N participants, M excluded`, so a scenario that runs with fewer devices than listed shows.
At `stopped` it adds the report to `scenarios` in `expected.json`.
At `aborted` or `canceled` the step fails with `scenario ID ended PHASE`.
nl6 gives no reason, so the runner reports the phase only.
At the timeout the step fails with `scenario ID: still PHASE TIMEOUT after start`, and cleanup stops the scenario.
A scenario that ended without its report in `expected.json` stays in nl6, and cleanup logs `scenario ID ended PHASE; its report is at GET /api/v1/scenarios/ID/report`.
nl6 keeps the last eight finished scenarios, and a finished scenario does not freeze the fleet.

#### `settle`

```yaml
- settle: 5s
```

The value is a positive duration.
The journal keeps recording, so a duplicate or late send still lands in `expected.json`.

## Wait for sends

A `wait` counts journal rows recorded after the last action step.
Before the first action it counts from the start of the run.
A `wait` does not move that point.

- Several waits after one action all count from the same place, in any order.
- A `wait` after a second action never counts rows of the first.
- `run`, `wait` and `settle` are not actions.

The runner takes the point before it sends the action's request, because nl6 can record a send before the request returns.

Matching rules:

- `count` means at least.
  Duplicates are for your comparison against `events` to catch, not for the wait.
- Only rows with outcome `sent` match, unless `attempted: true`.
- `each_device: true` fails at once when no device of the fleet exports the protocol.
- A wait fails when the journal was restarted, stopped or dropped rows.
  See [Troubleshooting](#troubleshooting).

At the timeout the step fails with what it saw and the last five rows of the run:

```text
nl6-e2e: step 1 (wait): timed out after 1s waiting for protocol=yang-push kind=subscription-started count>=2 each_device
  device 10.42.0.1: saw 1 of 2
  device 10.42.0.2: saw 0 of 2
  device 10.42.0.3: saw 0 of 2
last 1 rows of the run:
  seq=1 2026-12-24T10:15:02.118Z device=10.42.0.1 yang-push entry="" kind="subscription-started" subscription_id=6 outcome=sent
```

## Run a test

```bash
nl6-e2e run test.yml --nl6 http://127.0.0.1:8080 --out expected.json
```

Expected output, for the test file above with `run: echo collector is up` as its first step:

```text
step 1 (run): start
  | collector is up
step 1 (run): done in 6ms
step 2 (wait): start
step 2 (wait): done in 1ms
step 3 (interface): start
step 3 (interface): done in 0s
step 4 (wait): start
step 4 (wait): done in 0s
step 5 (settle): start
step 5 (settle): done in 5s
cleanup: deleted 3 devices
nl6-e2e: 10 rows from 3 devices in 5.01s, wrote expected.json
```

Progress goes to stderr.
The last line goes to stdout, and only on success.

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| **`--nl6`** | URL | `http://127.0.0.1:8080` | Base URL of the nl6 REST API. |
| **`--out`** | path | `expected.json` | Where to write the expected file. |
| **`--reuse`** | bool | `false` | Run on a fleet that already holds devices, and leave those devices. |
| **`--keep`** | bool | `false` | Leave the devices this run created. |

Options may come before or after the test file.
One dash works as well as two.

The run goes in this order:

1. Read the nl6 version and check the startup flags against the `nl6` block.
2. Refuse a silent fleet, unless the test file requires **`-fidelity`**.
3. Wait until nl6 creates no device batch, for example the one **`-auto-start-ip`** starts.
   Then refuse a fleet that already holds devices, unless **`--reuse`**.
4. Start the journal, before any device exists, so the start burst is recorded.
5. Run the `before_fleet` commands.
6. Create the devices, then the links.
7. Run the steps in order.
8. Take the fleet snapshot and read every row of the run.
9. Clean up.
10. Write the expected file.

Before step 1 the runner checks that **`--out`** is not a directory and that it can create a file in the directory of **`--out`**.
When it cannot, it prints `nl6-e2e: cannot write PATH: REASON` and exits `2` without calling nl6.
Nothing changes in nl6 before step 4.
A failed run writes no expected file, and an earlier file at **`--out`** stays as it was.
The file is replaced in one rename, so a reader sees the old file or the new one.

## Clean up after a run

Cleanup runs once the journal has started: on success, on a failed step and on `SIGINT` or `SIGTERM`.

1. Stop the journal.
   The rows stay readable in nl6.
2. End the run's scenario if its report is not in the expected file.
   A running scenario is stopped, and one that never started is deleted.
   This happens even with **`--keep`**, because a running scenario freezes the fleet.
   A scenario that has ended stays in nl6 with its report.
3. Wait until nl6 creates no device batch, unless **`--keep`**.
   A batch goes on after the runner stops waiting for it, for example after an interrupt during creation.
4. Delete every device that is in the fleet now and was not there before the run, unless **`--keep`**.

Cleanup has 60 seconds for everything before the device deletes.
The deletes take as long as the fleet is large, one request per device, and stop at the first one nl6 does not answer within 30 seconds.
A second `SIGINT` or `SIGTERM` ends the process at once.
A cleanup failure fails the run.

With **`--reuse`**, the devices already in the fleet keep sending, and the journal records them.
Their sends are in `expected.json`, and `each_device` counts them as exporters too.
Cleanup deletes every device that appeared during the run, whoever created it, with or without **`--reuse`**.
Make sure nothing else creates devices on that nl6 while a run is in progress.

## Print the start flags

```bash
nl6-e2e flags test.yml
```

Expected output, for a file with `flags: [-netconf-enable, -trap-interval=5s]` and `authorized_keys: /srv/e2e/keys/id_ed25519.pub`:

```text
-netconf-enable -trap-interval=5s -netconf-authorized-keys=/srv/e2e/keys/id_ed25519.pub
```

The line is safe to paste into a shell.
A flag that a shell would split or run, such as `-trap-community=a b`, is printed in single quotes.

The flags come in file order on one line, ready to paste after the nl6 command or into the `command` of a Compose service.
`authorized_keys` comes last, as an absolute path.
A relative `authorized_keys` is resolved against the directory of the test file.
The runner does not check that the file exists.

## Print the schema

```bash
nl6-e2e schema > expected.schema.json
```

The output is the JSON Schema of `expected.json`, the same document the docs site serves at `https://nl6.eu/schemas/e2e-expected-1.json`.
Generate types for your own language from it.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | Every step completed, the journal lost no rows, cleanup succeeded and the expected file was written. |
| `1` | The run failed: preflight, a step, the journal, cleanup or writing the file, or the run was interrupted by `SIGINT` or `SIGTERM`. The reason is on stderr. |
| `2` | Usage error, unknown command, a test file that does not load or an **`--out`** that cannot be written. |

Exit `0` says nothing about your application.
Compare `expected.json` with what it received.

## Start the routers before the collector

A collector that starts after the devices misses their YANG-Push start burst.
Record the attempts, start the collector, then make the devices send the burst again.

```yaml
steps:
  - wait:                                   # the devices tried to start their subscriptions
      sent: {protocol: yang-push, kind: subscription-started, each_device: true, attempted: true}
      timeout: 60s
  - run: docker compose up -d --wait netcalyx
  - yangpush-reset: {collector: 10.254.0.1:10100}
  - wait:                                   # counts only rows after the reset
      sent: {protocol: yang-push, kind: subscription-started, each_device: true}
      timeout: 60s
```

`attempted: true` lets the first wait count sends that failed while nothing listened.
The second wait counts from the reset, so it sees only the new burst.

## Troubleshooting

A failed run ends with an error on stderr whose first line starts with `nl6-e2e: `.
The lines before it are progress, and a long error continues on the lines after it.
A failure inside a step also carries the step, as in `nl6-e2e: step 2 (wait): `.

| Message | Probable cause | Recovery |
|---------|----------------|----------|
| `line N: ${NAME} is not set in the environment, or is empty` | The test file uses a variable the environment of `nl6-e2e` does not hold, or holds as an empty string. | Export it, or source the env file of your stack before the run. |
| `yaml: line N: did not find expected ',' or '}'` on a line with `${NAME}` | An unquoted reference inside `{...}` or `[...]`. | Quote it, or write the mapping in block style. See [Variables](#variables). |
| `fleet.devices[0].labels: the key 1 must be a string, write it in quotes` | A device block, a link or a scenario holds a mapping key that YAML reads as a number or a boolean. nl6 takes these blocks as JSON, which has string keys only. | Quote the key: `{"1": a}`. |
| `cannot reach nl6 at URL (--nl6): ...` | nl6 is not running, or **`--nl6`** points elsewhere. | Start nl6, or pass its REST API URL with **`--nl6`**. |
| `interrupted` | The run got `SIGINT` or `SIGTERM`. Cleanup still ran, and any cleanup failure follows on the next line. | Rerun when ready. |
| `nl6 was not started the way the test file requires:` followed by `-NAME: nl6 has "X", the test file requires "Y"` or `-NAME: nl6 has it unset, the test file requires it set` | nl6 runs with other flags than the `nl6` block asks for. | Restart nl6 with the output of `nl6-e2e flags test.yml`. |
| `nl6 does not report -NAME: it is unknown or carries a credential, so a test file cannot require it` | The flag is misspelled, unknown to this nl6 version, or a credential flag. | Fix the name, or drop the flag from `nl6.flags`. |
| `the fleet is silent (-fidelity or POST /api/v1/fidelity): interface changes send nothing` | nl6 runs with **`-fidelity`**, or fidelity was switched on at runtime. | Start nl6 without **`-fidelity`**, or switch it off with `POST /api/v1/fidelity`. If the test wants a silent fleet, add `-fidelity` to `nl6.flags`. |
| `the fleet already holds N devices: delete them, or pass --reuse to run next to them` | An earlier run with **`--keep`**, or another client, left devices. | Delete them, or pass **`--reuse`**. |
| `nl6 is still creating a device batch after 5m0s: run again when it is done` | Another batch, for example the one **`-auto-start-ip`** starts, was still running after the 5 minutes the runner waits before it reads the fleet. | Run again when `create_batch_in_progress` of `GET /api/v1/status` is `false`. |
| `the journal was restarted during the run` | Another client sent `POST /api/v1/journal` while the run was in progress. The rows of the run are gone. | Make sure only one client drives the journal, then rerun. |
| `the journal was stopped during the run: sends after that were not recorded` | Another client sent `POST /api/v1/journal` with `{"enabled": false}` while the run was in progress. | Make sure only one client drives the journal, then rerun. |
| `the journal dropped rows: N rows were overwritten` | The run recorded more than the 100,000 rows the journal keeps. | The capacity is fixed at 100,000 rows. Record fewer rows: fewer devices, shorter `settle` and `wait` steps, or a larger mean **`-trap-interval`** and **`-syslog-interval`**. |
| `journal row seq N has cause "X", which nl6-e2e does not know` or `has outcome "X"` | nl6 is newer than the runner. | Use the `nl6-e2e` of the same release as nl6. |
| `step N (wait): timed out after T waiting for ...` | The sends did not happen, or the match does not fit the rows. | Compare the match with the last rows the message prints. |
| `cleanup: nl6 is still creating a device batch: devices of this run will remain` | A batch was still running when the 60 seconds of cleanup ran out. | Wait for the batch to end, then delete its devices, for example with `DELETE /api/v1/devices/{id}`. |
| `nl6 did not answer a device delete within 30s: N devices of this run remain` | Cleanup deletes the devices one by one, and nl6 did not answer one of the requests. | Check that nl6 is healthy, then delete the rest, for example with `DELETE /api/v1/devices` when the fleet holds nothing else. |
| `step N (run): command exited with code C` | Your command failed. | Read its output above the message, prefixed `  | `. |
