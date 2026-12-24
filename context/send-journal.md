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
An INFORM retransmission never re-enters `fireWithCtx`, so the row is the origination.
YANG-Push writes one row per message, not per push, so a paged push-update gives several rows with one `subscription_id`.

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

## The journal is not a ledger

The journal has no identity to hold.
It can drop rows on overflow and it is cleared on every start, so a count read from it is a lower bound.
The scenario ledger stays the count authority.
Never derive a ledger bucket, a status counter or a scenario result from journal rows, and never make a journal row a condition of a ledger add.

## The off path is one atomic load

Every site checks `journal.Recording()` first and builds nothing when it is false: no row, no `ifNameFn` call, no `ifaces` closure call.
A fleet that did not ask for the journal pays one atomic load per send.
`TestSyslogJournalOffWritesNothing` counts the name lookups to pin it.
`Record` checks the flag again under the lock, so a row racing `Stop` is dropped and one racing `Start` lands in the new run.

## Seq never resets

`Start` clears the rows and `dropped_rows` but keeps `nextSeq`.
A cursor from an earlier run then never matches a row of a later one, so a poller cannot read a new row as one it already saw.
`Rows` compares `since` in `uint64` before converting to `int`, so a huge cursor cannot overflow.

## One source for if_name

Trap and syslog rows and the snapshot take the interface name from `deviceIfNameFn`.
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

## A new flag must be classified

`GET /api/v1/flags` is default-deny: `startupFlags` reports only names in `reportedFlags`.
A flag in neither `reportedFlags` nor `secretFlags` is left out at runtime, so a new credential flag cannot leak by default.
`TestStartupFlagsEveryFlagClassified` fails until each registered flag sits in exactly one set, and `TestStartupFlagsNoStaleNames` fails on a classified name that is no longer registered.
The tests read flag names from the source with `go/parser` (`registeredFlags` in `docs_catalog_drift_test.go`), because the flags are registered as local pointers inside `main()` and are absent from `flag.CommandLine` under `go test`.
Moving the registrations into a `registerFlags(fs)` function would have rewritten every use of those pointers in `main()`.
The source scan keeps the guarantee with a small diff.
Its gap: a flag registered through a wrapper the scan does not know escapes the test, and the runtime default-deny still keeps it out of the response.
`-trap-snmpv3-user` is secret because a USM user name is half of a credential.
`-netconf-tls-default-username` is reported, because the CA check gates access and the name alone grants nothing.
