# Walk models

Each subdirectory here is one model: a captured SNMP walk that `make gen-walk-profile` renders into `go/nl6/resources/<slug>/<slug>_snmp_walk.json`.
A link to a directory is a model too.
A plain file here, such as this one, is not a model, and neither is an entry whose name starts with a dot.
The decisions behind the tool and its limits are in [`context/walk-profile.md`](../../../../context/walk-profile.md).

A model carries only data that may be published, with its provenance.
Remove or replace addresses, names, serial numbers and every other private value before the walk comes here.

A model is refused when it leaves no row to serve, when another part of the profile has one of its OIDs, or when it has interfaces and another part has some too.

## Adding a model

1. Write the three files and run `make gen-walk-profile`.
2. Read the report: it lists each row left out, with its reason, and the notes on what nl6 answers otherwise.
   It goes to standard output, or to the file that `-report` names, and it is not committed.
   Rows under the device's own enterprise number are left out until their MIB joins `ifindex_columns.tsv`.
3. Commit the rendered part with the model.
   `TestCommittedOutputsMatchModel` fails when a part is missing, differs from its model or has no model.
4. A new slug is a new device type.
   `go/nl6` has tests that list the device types, such as `TestFlowCapabilityCompleteness`, and tests that pin the rows of every shipped profile, such as `TestShippedOIDsUnchangedOnTheWire`.
   They fail until the type is registered there and its rows are pinned.

## Files

A model has three files, `provenance.json`, `allow.json` and `walk.jsonl`, and every key below is required.
Any other entry in its directory is an error, even a hidden one: a raw capture holds private values and must not be committed next to the walk.
Only `.DS_Store` is accepted, because macOS writes it by itself and `.gitignore` keeps it out.
An unknown, repeated or `null` key is an error.

### `provenance.json`

Every value is a string, and only `own_pen` may be empty.

| Key | Value |
|---|---|
| `slug` | Name of the profile, equal to the name of the directory: letters, digits, `_` and `-` |
| `model` | Hardware model of the device |
| `software` | Software and version of the device |
| `captured` | Date of the capture, as free text |
| `own_pen` | Enterprise number of the vendor, or `""` for a device that serves no enterprise arc |
| `tool_version` | Version of the tool that made the walk, as free text |
| `publication_approved_by` | Who agreed to the publication |
| `licence` | Terms under which the walk may be redistributed |

### `allow.json`

`subtrees` is the list of the parts of the MIB tree the walk may carry.
A walk row outside all of them is an error.

| Key of a subtree | Value |
|---|---|
| `oid` | Root of the subtree, with its leading dot |
| `reason` | Why the walk may carry it, never empty |

### `walk.jsonl`

One JSON object per line, sorted by OID as numbers, with no OID twice and no blank line.

| Key | Value |
|---|---|
| `oid` | OID of the object, with its leading dot |
| `type` | `INTEGER`, `OCTET STRING`, `OBJECT IDENTIFIER`, `IpAddress`, `Counter32`, `Gauge32`, `TimeTicks`, `Counter64` or `Opaque` |
| `value` | String with the value the device sent |

A number is in decimal, an `OCTET STRING` or an `Opaque` in lower-case hexadecimal without separators, an `OBJECT IDENTIFIER` in dotted form with its leading dot, and an `IpAddress` in dotted form.

```json
{"oid":".1.3.6.1.2.1.2.2.1.2.1","type":"OCTET STRING","value":"65746830"}
```
