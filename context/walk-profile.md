# Walk profiles (`go/cmd/walk-profile`)

Engineering record for the tool that turns a captured SNMP walk into a resource part.
Files: `go/cmd/walk-profile/` (the tool), `go/nl6/walk_profile_rules_test.go` and `go/nl6/walk_profile_synthetic_test.go` (the two tests that tie it to nl6).
The model format is in `go/cmd/walk-profile/models/README.md`.

`make gen-walk-profile` renders each model of `go/cmd/walk-profile/models/` into `go/nl6/resources/<slug>/<slug>_snmp_walk.json`.
It prints `no models` when that directory holds no model.
The tool reads a walk that is already sanitised: it does not capture and it does not anonymise.

## The promise

Every row the tool writes is a row the device sent, with the type the device gave it and its ifIndexes renumbered.
A row that cannot be served that way is left out and listed with its reason.
Every row of the walk is in the part or in the report, once, and the report goes out before the part is written.
What the tool adds is one `ifHCInOctets` key per interface, whose value nl6 never serves.

The promise is about the part, and nl6 answers more than the part.
What nl6 adds by itself:

- The interface columns of its engine, for each interface: the 23 `cycler_columns` of `nl6rules.json`, with their own values.
  Only `ifAdminStatus` and `ifOperStatus` start from the rows of the part.
  The report has one note that lists the columns for which an interface has no row in the walk.
- `sysUpTime.0`, `sysName.0` and `sysLocation.0`.
- The metric objects (such as CPU and memory) that `vendorOIDs` lists for the device type.
- The LLDP tables and the `ifAlias` of a port, where a topology link is configured.

Decoding is strict so that the promise holds.
A key that is absent, `null`, repeated or in the wrong case is an error, because the JSON decoder would turn it into an empty value the device never sent.

## Two sources of facts, both checked in

**`nl6rules.json` holds nl6's own rules.**
`go/nl6` is `package main`, so the tool cannot import it.
`TestWalkProfileRulesSnapshot` builds the file from the real tables (`oidTypeTable`, `ifCyclerColumns`, `vendorOIDs`, the live system objects, the LLDP root, the sentinels) and compares it with the committed one.
A change to one of those tables fails that test until `make gen-walk-profile-rules` is run.
The rules decide what a render keeps, so three steps follow such a change, in this order:

1. `make gen-walk-profile-rules` writes the new snapshot.
2. `go test ./cmd/walk-profile/ -run TestSyntheticRendersGolden -update`, run from `go/`, refreshes the golden part and its report: read each changed line.
   When an interface gets another ifIndex there, the exceptions of `walkProfileAnsweredOtherwise` in `walk_profile_synthetic_test.go` move with it.
3. `make gen-walk-profile` renders the models again.

The file also carries values encoded by nl6's own encoder, so a change in the encoder is seen as well and not only a change in a table.

**`ifindex_columns.tsv` holds the MIB facts**: the columns that hold an ifIndex, every readable scalar and the INDEX clause of every table that 14 MIBs define under mib-2 (`.1.3.6.1.2.1`).
`extract-ifindex.sh` writes it from `snmptranslate`, which CI lacks, so the tests read the committed file.
Its rows are pinned by a SHA-256: review the diff of a new extract before updating the digest.
The script prints nothing and exits 1 rather than write an incomplete extract, because a table missing there is a table missing from every profile.

## Decisions, and the measurement behind each

The counts are over the 30,107 SNMP rows of the 32 shipped profiles.

- **A row of an object the extract does not know is dropped.**
  Its index may hold an ifIndex, which would keep its old number.
  The extract therefore covers every standard MIB the shipped profiles use.
  With the seven interface and IP MIBs alone, 15,091 standard rows would be dropped, 13,943 of them from ENTITY-MIB.
- **A scalar is a listed scalar followed by `.0`.**
  Ending in `.0` proves nothing: 974 `entAliasMappingIdentifier` rows and 84 `ospfNbrTable` rows do.
- **`0` stays `0`, in an index as in a value.**
  It means no interface, and 403 of the 415 `ifStackTable` rows carry one.
  In ifTable and ifXTable, where the index is an interface, a `0` is refused.
- **ifIndexes are renumbered from 1 without gaps.**
  nl6 ignores an ifIndex above `maxResourceIfIndex`, and real devices go far above it.
- **A pointer follows the renumbering whatever table it points into.**
  `ipAddressPrefix` points into `ipAddressPrefixTable`, whose first index part is an ifIndex.
- **An interface whose `ifDescr` cannot be served leaves the interface set.**
  With a number, it would answer counters and no `ifDescr`.
  nl6 does not type `ifDescr`, so an all-digit name such as `42` would go out as an INTEGER, and a device that names its ports `1`, `2`, `3` renders without them until the column is typed in `oidTypeTable`.
- **A state row holds a state.**
  An `ifAdminStatus` outside 1 to 3 or an `ifOperStatus` outside 1 to 7 is dropped, because nl6 seeds its state engine from these rows and takes any such value for up.
- **A profile has one interface set.**
  A model with interfaces cannot join a profile whose other parts have some, even when no OID is equal, because nl6 would serve both sets as one device.
- **Textual conventions do not find every ifIndex.**
  Six columns of older MIBs are plain INTEGER or Integer32, such as `ipAdEntIfIndex`.
  The script lists every column whose text mentions ifIndex and fails on one without a decision.
- **`hrSystemUptime.0` is kept.**
  The row marks that the profile serves the object, and nl6 answers it live.

## Limits

- A device without HC counters, or without `ifXTable`, answers them in nl6.
  The engine serves every one of its columns for every interface, and the note of the report is the only trace.
- The report has a note for a kept row whose index holds an OBJECT IDENTIFIER other than `.0.0` or an address with a zone.
  An agent may put an ifIndex there, the MIB does not say so, and the number is not changed.
- The value columns of `ipv6ScopeZoneIndexTable` are zone indexes, which can equal an ifIndex.
  They are kept as they are, without a note.
- A pointer into a vendor table is kept as it is, and so is any ifIndex in it.
- Vendor rows are dropped as unknown, even under the device's own enterprise number, until their MIB joins the extract.
- The extract lists tables and not their columns, so a column number a table does not have is not detected.
- nl6 derives `ifOperStatus`.
  The report has a note when admin status down or testing contradicts the captured value.
  It has none for a subinterface captured up over a parent that is not up, which nl6 answers as `lowerLayerDown(7)`.
- A bundle that loses a member can read down with the other one, without a note.
  nl6 takes a higher layer with exactly one active lower layer for its child, and one with several for an aggregate with its own state.
  When a member leaves the interface set its `ifStackTable` row is dropped, so a bundle of two members then follows the one that is left.

## Mistakes that are easy to reintroduce

- Accepting any instance that ends in `.0` as a scalar.
- Mapping `0` like any other ifIndex.
- Building the interface set before the `ifDescr` rows are checked.
- Comparing OID prefixes as text without the arc boundary: `.1.3.6.1.2.1.1` is not a parent of `.1.3.6.1.2.1.10`.
- Checking the tool against its own golden file only.
  `TestWalkProfileSyntheticLoadsClean` loads the golden part through nl6, which is what catches a rule the two sides read differently.
