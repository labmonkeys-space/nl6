# Send journal, fleet snapshot and startup flags

Read this before changing `send_journal.go`, `send_journal_api.go`, `fleet_snapshot.go`, `startup_flags.go`, or a `journalFire` or `send` site in the trap, syslog and YANG-Push exporters.
Read [The runner](#the-runner) before changing `go/cmd/nl6-e2e`.
The user-facing reference is `docs/reference/send-journal.md`.

The three views exist so a team that builds a monitoring application can compare what nl6 sent and what the fleet looks like with what their application received.
Each decision below protects that comparison.
A later change that looks like a cleanup can undo any of them.

## A row is written at the outcome of the write

Each exporter writes its row where the write has returned: `TrapExporter.fireWithCtx`, `SyslogExporter.fireWithCtx` and `YangPushExporter.send`.
Never move a row to the fire decision.
A fire that a scenario gate or `-fidelity` refuses never reaches the write, so it sends nothing and must write no row.
A row at the decision would claim a send the collector can never receive.
`sent` means the write reached the kernel, the meaning the status counters and the scenario ledger already have.
Every failure branch of the funnel writes `send-failed` exactly once, including the syslog closing-drop, which the ledger counts as `dropped` and not as a send failure.
An INFORM retransmission never re-enters `fireWithCtx`, so the row is the origination, written at the first transmit.
It says nothing about the acknowledgement.
YANG-Push writes one row per message, not per push, so a paged push-update gives several rows with one `subscription_id`.
`time` is stamped by `Record`, just after the write returned.
`seq` is record order: exact within one YANG-Push device, whose run loop sends in order, and approximate across devices and protocols, whose sends race to the lock.
`collector` is the resolved `ip:port` for trap and syslog and the configured `host:port` string for YANG-Push, because that is what each exporter holds.

## -fidelity silences state-change rows

`fidelityMutesBackground` mutes `sourceStateDriven` as well as `sourceBackground`.
Under `-fidelity`, on a device no running scenario claims, a state change sends no trap, no syslog message and no YANG-Push change update (`gateEvent` drops it), so it writes no row.
On-demand trap and syslog fires are not muted, so they are sent and recorded.
A test kit that needs state-change rows must run without `-fidelity` and filter rows by `cause` and interface instead.
Keep the reference page in step if the fidelity rule changes.

## Scenario-scheduler sends are excluded

`journalCauseFor(sourceScenario)` returns `ok == false`, and every site returns before it builds a row.
A load-test scenario fires thousands of sends per second.
Recording them would evict the event rows a test reads from the 100,000-row ring within seconds.
The scenario report already counts them exactly.
A state-change or on-demand send inside a scenario window is not `sourceScenario` and does write a row.
A `yang-push` scenario has no scheduler of its own: it gates the device's own schedule, so its in-window pushes are journaled as `periodic`.

## The journal is not a ledger

The journal has no identity to hold.
It can drop rows on overflow and it is cleared on every start, so a count read from it is a lower bound.
The scenario ledger stays the count authority.
Never derive a ledger bucket, a status counter or a scenario result from journal rows, and never make a journal row a condition of a ledger add.

## The off path is one atomic load

Every site checks `journal.Recording()` first and builds nothing when it is false: no row, no interfaces element.
A fleet that did not ask for the journal pays one atomic load per send.
`TestTrapJournalOffWritesNothing` and `TestSyslogJournalOffWritesNothing` pin that the record step allocates nothing with the journal off.
`TestYangPushJournalOffSkipsInterfaces` pins that a change update's states cost `send` nothing then.
The YANG-Push run loop builds the one-element states slice of an undampened change before the gate, because the message needs it too.
Only a refused change pays for it unused.
`Record` checks the flag again under the lock, so a row racing `Stop` is dropped and one racing `Start` lands in the new run.

The ring is allocated as rows arrive, up to roughly 30 to 45 MB when full.
`Stop` keeps it, so the rows stay readable, and the next `Start` releases it.
On a large fleet with YANG-Push it can wrap in under a minute.

## Seq never resets, and start_seq marks a run

`Start` clears the rows and `dropped_rows` but keeps `nextSeq`.
A cursor from an earlier run then never matches a row of a later one, so a poller cannot read a new row as one it already saw.
`Rows` compares `since` in `uint64` before converting to `int`, so a huge cursor cannot overflow.

`Start` sets `start_seq` to `nextSeq`, so it changes on every start, and a client sees that another client restarted the journal.
`Start` and `Stop` return the header from their own critical section, and the POST handler answers it.
The handler used to read the header under a second lock hold, so a row recorded in between raised `next_seq` and a client that took its baseline from the response skipped that row.
Never build the start response from a second read.

## A trap or syslog row names the interface the message resolved with

`fireWithCtx` resolves into a copy of the template context with `resolveWith`, which applies the overrides to that copy.
The row takes `if_index` and `if_name` from the copy, the values the templates used.
The encoders read the original context: an `Uptime` override must not reach the trap `sysUpTime.0` header, and a `SysName` or `DeviceIP` override must not reach the syslog HOSTNAME fallback.
Resolving into the caller's context once did both, and `TestTrapUptimeOverrideStaysOffTheHeader` and `TestSyslogSysNameOverrideStaysOffTheHostname` pin it.
A background fire, and an on-demand fire without an `IfIndex` override, draws a random interface, and only the message and the row know which one.
A row lists the interface when the entry's templates reference `IfIndex`, `IfName` or `IfAdminStatus`, decided once at catalog load (`preEncodedEntry.usesInterface`, `SyslogCatalogEntry.usesInterface`), or when the fire carries an interface event.
Statuses come only from the event.
An `ifIndex` below 1 names no interface, so an optical alarm, which pins `IfIndex` to 0 and puts the channel in `IfName`, lists none: a `state-change` row may list no interface.
A row whose entry failed to resolve names no interface.
The copy is a stack value, so the allocations per fire are unchanged.
An `IfIndex` override above 0 picks the interface before the context is built (`fireOrigin.interfaceFor`), so `IfName` and `IfAdminStatus` describe that interface unless the caller overrides them too.
It does not set `origin.ifIndex`, because an override is not an interface event: a `coldStart` fired with one still lists no interface.

## One source for if_name

Trap and syslog rows and the snapshot take the interface name from `deviceIfNameFn`, the trap and syslog rows through the template context, unless an `IfName` override replaced it.
The YANG-Push row takes it from `devIfDescr`, which gives the same name for every `ifIndex > 0`.
A test matches a row against the snapshot by `if_name`, so a second name source would break the match without failing any single-view test.
`TestJournalEndToEndInterfaceDown` checks the three rows and the snapshot agree, with the exporters built on the production name functions.

## The syslog row carries the wire values

`journalFire` takes `app_name` and `msgid` from `SyslogEncoder.Identity`, the method each encoder also uses to write those fields.
The resolved message is not what went out: the encoder sanitises both fields, RFC 3164 cuts the TAG to 32 characters, and RFC 3164 has no MSGID.
A row built from the resolved message reported a `msgid` under 3164 that never reached the wire.
Keep the rule in the encoder.
A second copy in the exporter would drift from the wire on the next encoder change.

## Statuses use IF-MIB names

Rows and the snapshot spell statuses with `ifMIBStatusLabel`: `up`, `down`, `lowerLayerDown` and the other IF-MIB labels.
The older interface-state endpoints spell them `UP`, `DOWN`, `LOWER_LAYER_DOWN`.
Do not align the new views with the old spelling.
A test compares them with SNMP and YANG data, which use the IF-MIB names.

## The three views share the API envelope

The journal, the snapshot and the flags report answer through `sendDataResponse` and their errors through `sendErrorResponse`.
One consumer reads all three, so a second response shape would cost every client a special case.

## A new flag must be classified

`GET /api/v1/flags` reports the value each flag was started with, from `flag.CommandLine`.
A runtime switch (`POST /api/v1/fidelity`, `POST /api/v1/profiling`, `PUT /api/v1/netconf/tls`, `POST /api/v1/topology`) does not change it, so never describe it as the value in force.
`GET /api/v1/fidelity` gives the fidelity value in force.
The report is default-deny: `startupFlags` reports only names in `reportedFlags`.
A flag in neither `reportedFlags` nor `secretFlags` is left out at runtime, so a new credential flag cannot leak by default.
`TestStartupFlagsEveryFlagClassified` fails until each registered flag sits in exactly one set, and `TestStartupFlagsNoStaleNames` fails on a classified name that is no longer registered.
The tests read flag names from the source with `go/parser` (`registeredFlags` in `docs_catalog_drift_test.go`), because the flags are registered as local pointers inside `main()` and are absent from `flag.CommandLine` under `go test`.
Moving the registrations into a `registerFlags(fs)` function would have rewritten every use of those pointers in `main()`.
The source scan keeps the guarantee with a small diff.
Its gap: a flag registered through a wrapper the scan does not know escapes the test, and the runtime default-deny still keeps it out of the response.
`-trap-snmpv3-user` is secret because a USM user name is half of a credential.
`-netconf-tls-default-username` is reported, because the CA check gates access and the name alone grants nothing.

## The runner

`go/cmd/nl6-e2e` drives a running nl6 from a YAML test file, waits on the journal and writes `expected.json`.
The user-facing pages are `docs/reference/e2e-runner.md` and `docs/reference/e2e-expected.md`.
It never predicts a send and never judges the application.
It holds no trap OID, catalog entry or rule about what a state change emits, outside test fixtures.
Exit 0 means every step completed, the journal lost no rows and cleanup succeeded.

### Decisions

- **YAML, with its own SBOM.**
  A test file needs comments, and JSON has none.
  A shell command fits in a JSON string, but a multi-line one is awkward there.
  `gopkg.in/yaml.v3` is linked by the runner and not by the simulator.
  So `make check-sbom-coverage` cannot cover the runner, and the release ships `nl6-e2e.sbom.spdx.json` next to the simulator's.
  `scripts/curate-product-sbom.mjs` takes the product from the SBOM file name, so `<product>.sbom.spdx.json` is curated against the file-root package `<product>-linux-amd64`.
- **The first cursor is `start_seq` minus one.**
  `since` is exclusive and `start_seq` is the seq of the run's first row, so a first read from `start_seq` skips that row.
  No server change was made for the runner.
- **The mark.**
  A wait counts rows after the mark.
  `openJournal` sets it to `start_seq - 1`.
  Only an action step moves it, to `next_seq - 1` read just BEFORE the action's request, because nl6 records a trap or syslog row before the POST returns.
  The actions are `interface`, `trap`, `syslog`, `yangpush-reset` and `scenario`.
  A wait does not move the mark, so several waits after one action count from the same place in any order.
  A wait used to move the mark to the last row it read.
  When one poll returned the trap row and the syslog row together, a wait for the trap consumed both, and the next wait for the syslog timed out, depending on poll timing.
  In exchange, "N more of the same" after a wait cannot be written.
  Raise `count` on one wait instead.
- **Flags are written `-name=value`.**
  A bare `-name` is boolean true.
  The list is then unambiguous without knowing which nl6 flags take a value.
  Preflight compares the value with `GET /api/v1/flags`.
  nl6 reports each flag as its `Value.String()`, so `-syslog-interval=1m` comes back as `1m0s`.
  A plain string compare refused an nl6 started with the runner's own `flags` output, so `sameFlagValue` compares two values that both parse as durations, or both as booleans, by value, and anything else as a string.
  The `-flow-*` interval flags also take bare seconds and report a duration, so a bare number required of a duration compares as seconds.
- **No Windows binary.**
  `run` steps execute through `sh -c` in a process group of their own.
  `command_unix.go` is the only implementation, so the command does not build for Windows.
- **Cleanup on failure and on interrupt.**
  A failed run that leaves devices and a recording journal makes the next run fail at the empty-fleet check.
  Cleanup runs on a fresh context with a 60 s budget, because the run's context is already cancelled after SIGINT.
  The first signal cancels the run and releases the handler, so a second signal ends the process.
  A running scenario is stopped even under `--keep`, because it freezes fleet membership, and one that never started is deleted.
  A scenario that ended, by itself or by that stop, stays in nl6 and the log names its report: deleting it threw away the only account of an aborted or timed-out run, and a finished scenario freezes nothing.
  When the phase cannot be read, cleanup tries the stop and the delete both.
- **A device POST has 10 minutes, and cleanup waits for the batch.**
  nl6 answers `POST /api/v1/devices` only when the batch is done, and it finishes a batch whose client gave up.
  The 30 s request timeout cut such a POST short, and a cleanup that listed the fleet at once missed the devices the batch added later.
  The next run then failed at the empty-fleet check.
  So the device POST has its own 10 minute timeout, and cleanup polls `create_batch_in_progress` of `GET /api/v1/status` until it is false before it lists the fleet.
  Preflight polls the same field before it lists the fleet, for up to 5 minutes.
  A list taken while the auto-start batch still ran missed the devices that batch added later, and cleanup then deleted them as devices of the run.
- **Devices are deleted by ID.**
  Cleanup lists the fleet and deletes every device whose IP was not there at preflight.
  It calls `DELETE /api/v1/devices/{id}` with the ID the list reports.
  That includes devices another client created during the run, with or without `--reuse`.
- **Endpoints without the envelope.**
  `GET /api/v1/version`, `POST /api/v1/yangpush/reset` and the scenario endpoints answer a bare object, so the client reads them with `bare` or `send`, not `do`.
  The scenario report is copied as raw bytes.
  Everything else answers the `success`, `message`, `data` envelope.
  The fire and interface endpoints answer some refusals with `{"error": ...}`, which `send` also reads.
- **Contract fixtures.**
  `go/nl6/testdata/e2e-contract/` holds `journal.json`, `snapshot.json` and `flags.json`, the real output of the three read endpoints.
  `TestE2EContractFixtures` in `go/nl6` writes them with `go test ./nl6/ -run TestE2EContractFixtures -update-e2e-contract`.
  The runner's client tests decode them.
  A server change to those endpoints shows up as a fixture diff, and the runner's tests then run against the new shape.
  The other endpoints the client decodes are read in part: one to five keys of the device list, the status, the fidelity, the version, and the create, reset and scenario answers.
  `read-keys.json` in the same directory lists those keys per endpoint.
  `TestE2EContractReadKeys` in `go/nl6` requires every listed key in what nl6 answers, and `TestClientReadsContractKeys` in the runner requires the client to read exactly the listed keys.
  A whole-body fixture would pin the fields the runner ignores and change with every one of them.
  Before the list existed these answers came from the hand-written fake only, so a rename in nl6 left both suites green.
- **An unknown cause or outcome fails the run.**
  `buildExpected` puts every row in exactly one section and returns an error naming the seq for a value it does not know.
  A dropped row would make a file that silently misses sends.

- **Variables are expanded on the node tree, after a strict read of the file as written.**
  `LoadTestFile` reads the bytes twice.
  The first read is strict and checks the keys only, into `fileKeys`, whose values are untyped nodes.
  A typed first read refused `version: ${V}`, because the value is not a number yet.
  The second is a node tree in which `expandEnv` replaces `${NAME}`, and the values are decoded from that tree into a fresh struct.
  Decoding into the struct of the first read kept a stale value wherever the expanded one was null.
  Expanding the text before parsing would let a value change the structure of the file, and would expand a `run` command that the shell must expand.
  Only the command is left alone, so the `timeout` next to it is expanded.
  An unset or empty variable is an error, because an empty `device`, `collector` or `subscription_id` selects everything.
  The expanded value is a string unless it is one unquoted reference that holds a decimal integer.
  Clearing the tag and letting yaml type the value read `010` as 8 and `true` as a boolean.
  The SHA-256 in `expected.json` is of the bytes as written.

- **The cleanup budget does not cover the device deletes.**
  Cleanup deleted the fleet one request per device on the one 60 s context that the journal stop, the scenario stop and the batch wait share.
  A fleet that took longer left devices behind, the run exited 1 and wrote no `expected.json`, and the next run failed its empty-fleet check.
  A budget for the whole loop is a limit on the fleet size, and no fixed number fits a fleet of 3 and one of 30,000.
  So each delete is bounded by the request timeout alone, and the first one that runs into it ends the loop with one count of what is left.
  A second signal ends the process, which is the way out of a long delete.

- **`before_fleet` holds run steps only, and device creation is not a step.**
  A collector that must see a device's first sends has to start before the fleet exists.
  Making device creation a step would order everything in `steps`, but it changes every test file to serve that one case.
  `before_fleet` runs after the journal opens and inside the cleanup scope, so a failed command still stops the journal.
  Its commands go through `runner.step` as a `Step` with only `Run` set, so the timeout, output and exit code rules are the ones of a `run` step.

### Mistakes that are easy to reintroduce

- Moving the mark after the action, or in `Wait`.
  Both lose rows.
  `TestRunMarkBeforeAction` and `TestWaitsAfterOneActionShareTheMark` pin the rule.
- Reading the first page from `start_seq`.
  `TestWaitFirstReadsFromStartSeqMinusOne` pins it.
- Stopping at one journal page, or ending on a short page.
  A read pages until a page is empty or its last row is the newest the header names (`next_seq` minus one).
  A short page proves nothing: nl6 caps a read at its own maximum, which can be below what the client asks for.
- Killing only the shell of a `run` step at the timeout.
  A background child that ignores SIGTERM lives on.
  The whole group gets SIGTERM, then SIGKILL.
- Writing `expected.json` from a run whose journal was restarted, stopped by another client or dropped rows.
  A stop leaves `start_seq` and `dropped_rows` alone, so only `recording` shows it.
  Both are errors at every read, not only at the end.
- Cleaning up on the run's context.
  After an interrupt it is cancelled and nothing gets deleted.
- Adding a member to `Expected` without the schema.
  `TestSchemaMatchesTypes` compares the two.
- Closing a schema object with `additionalProperties: false`, or pinning `schema_version` with `const`.
  The site serves the schema from `main` at a URL that names only the major version.
  A closed schema rejects every file of a later minor version, which the evolution policy calls compatible.
  The objects stay open, `schema_version` is a `1.x.y` pattern, and `TestSchemaVersionMatchesConstant` ties `expectedSchemaVersion` to the pattern and to the major in `$id`.
  `cause` and `outcome` are enums because a new value is breaking, and `TestSchemaEnumsMatchFolding` ties them to `buildExpected`.
  The docs site serves the schema at its `$id`, copied by `make docs-build`.
