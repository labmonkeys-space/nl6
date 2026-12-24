# Send journal, fleet snapshot and startup flags

Read this before changing `send_journal.go`, `send_journal_api.go`, `fleet_snapshot.go`, `startup_flags.go`, or a `journalFire` or `send` site in the trap, syslog and YANG-Push exporters.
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
An on-demand or background fire draws a random interface, and only the message and the row know which one.
A row lists the interface when the entry's templates reference `IfIndex`, `IfName` or `IfAdminStatus`, decided once at catalog load (`preEncodedEntry.usesInterface`, `SyslogCatalogEntry.usesInterface`), or when the fire carries an interface event.
Statuses come only from the event.
An `ifIndex` below 1 names no interface, so an optical alarm, which pins `IfIndex` to 0 and puts the channel in `IfName`, lists none: a `state-change` row may list no interface.
A row whose entry failed to resolve names no interface.
The copy is a stack value, so the allocations per fire are unchanged.
An `IfIndex` override without an `IfName` override leaves the drawn interface's name in the message, and the row shows the same pair on purpose.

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
