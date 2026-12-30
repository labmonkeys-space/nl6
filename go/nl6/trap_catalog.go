/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

// SNMP trap catalog loader and selector.
//
// Resolves the two catalog open questions from design.md:
//   - OQ #1: weighted-random selection with per-entry `weight` (default 1).
//     Universal catalog weights: linkDown=40, linkUp=40, authenticationFailure=10,
//     coldStart=5, warmStart=5.
//   - OQ #3: embedded catalog path is resources/_common/traps.json.

package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/template"
	"time"
)

//go:embed resources/_common/traps.json
var embeddedCatalogFS embed.FS

const embeddedCatalogPath = "resources/_common/traps.json"

// Reserved OIDs that the encoder prepends automatically to every trap.
// Catalog authors MUST NOT include them in body varbinds.
//   - `sysUpTime.0` and `snmpTrapOID.0` are prepended unconditionally (design.md §D10).
//   - `snmpTrapEnterprise.0` is prepended when the catalog entry sets the
//     optional `snmpTrapEnterprise` field (follow-up issue #100).
const (
	oidSysUpTime0          = "1.3.6.1.2.1.1.3.0"
	oidSnmpTrapOID0        = "1.3.6.1.6.3.1.1.4.1.0"
	oidSnmpTrapEnterprise0 = "1.3.6.1.6.3.1.1.4.3.0"
)

// Catalog entry roles (correlate-state-notifications). A role-tagged entry
// reports an event of the device and is excluded from the scheduler's
// weighted-random Pick. An oper-status transition fires the link role of its
// direction. Empty role = untagged (scheduler-driven, never state-driven).
// Shared by trap + syslog.
const (
	roleLinkDown = "link-down"
	roleLinkUp   = "link-up"

	// Optical threshold roles (#347). Four rather than two, because a raise
	// and its clear are SEPARATE catalog entries here.
	//
	// The link roles above pair one OID with another: linkDown and linkUp are
	// distinct notifications. Ciena models an optical alarm the other way
	// round — ONE notification type (wsLinkStateAlarmNotification) whose
	// varbinds carry the condition state — so raise and clear share a trap OID
	// and differ only in the severity and condition-flag values. Reusing a
	// two-role pairing would have forced either a fabricated second OID or a
	// clear that a collector could not distinguish from a raise.
	roleOpticalSDRaise = "optical-sd-raise"
	roleOpticalSDClear = "optical-sd-clear"
	roleOpticalSFRaise = "optical-sf-raise"
	roleOpticalSFClear = "optical-sf-clear"

	// Restart roles. cold-start and warm-start tag a notification that names
	// the kind of restart, as coldStart and warmStart do. restart tags one that
	// follows either kind, as most syslog restart messages do. An entry carries
	// one role, so without restart a message sent after both kinds would need
	// two copies.
	//
	// Nothing fires these roles by itself: nl6 has no device restart. The role
	// keeps the entries out of Pick, and the on-demand endpoints still send
	// them by name.
	roleColdStart = "cold-start"
	roleWarmStart = "warm-start"
	roleRestart   = "restart"
)

// catalogRoles returns every accepted non-empty role, in the order the loader
// errors list them. validRole and both unknown-role errors read it, so the
// message cannot fall behind the check. A function rather than a package
// variable, so no caller can mutate the shared set.
func catalogRoles() []string {
	return []string{
		roleLinkDown, roleLinkUp,
		roleOpticalSDRaise, roleOpticalSDClear, roleOpticalSFRaise, roleOpticalSFClear,
		roleColdStart, roleWarmStart, roleRestart,
	}
}

// opticalRoleFor maps an evaluator transition onto the catalog role that
// publishes it. Keeping the mapping here, next to the constants, means the
// detection side never has to know catalog vocabulary.
func opticalRoleFor(cond opticalCondition, raised bool) string {
	switch {
	case cond == opticalCondSD && raised:
		return roleOpticalSDRaise
	case cond == opticalCondSD:
		return roleOpticalSDClear
	case raised:
		return roleOpticalSFRaise
	default:
		return roleOpticalSFClear
	}
}

// validRole reports whether a catalog `role` value is recognized. Empty is
// valid (untagged). Used by both trap and syslog catalog loaders.
func validRole(role string) bool {
	return role == "" || slices.Contains(catalogRoles(), role)
}

// stateTrapOIDs maps the well-known snmpTrapOIDs that report an event of the
// device to their notification name and the role such an entry needs. Used only
// to warn when an entry has one of them and no `role`.
var stateTrapOIDs = map[string]struct{ name, role string }{
	"1.3.6.1.6.3.1.1.5.1": {"coldStart", roleColdStart},
	"1.3.6.1.6.3.1.1.5.2": {"warmStart", roleWarmStart},
	"1.3.6.1.6.3.1.1.5.3": {"linkDown", roleLinkDown},
	"1.3.6.1.6.3.1.1.5.4": {"linkUp", roleLinkUp},
}

// allowedTemplateFields enumerates the twelve-field unified template
// vocabulary shared between trap and syslog catalogs. Any other
// {{.Name}} reference in OID or value strings is rejected at catalog
// load time.
//
// Class 1 device-context fields (SysName, Model, Serial, ChassisID,
// IfName) are populated per fire from FieldResolver; the remaining
// four are per-fire scalars from the scheduler/exporter.
//
// Class 2 random-per-fire fields (PeerIP, User, SourceIP, RuleName, …)
// are explicitly deferred to a future change and remain rejected.
var allowedTemplateFields = map[string]struct{}{
	"IfIndex":   {},
	"IfName":    {},
	"Uptime":    {},
	"Now":       {},
	"DeviceIP":  {},
	"SysName":   {},
	"Model":     {},
	"Serial":    {},
	"ChassisID": {},
	// NowLocal is the fire time as a human-readable local timestamp
	// ("2006-01-02 15:04:05"). Added for CIENA-WS DateAndTime varbinds,
	// whose MIB type is a DisplayString date — {{.Now}} (epoch seconds)
	// there would hand collectors an opaque integer where real hardware
	// puts a date.
	"NowLocal": {},
	// Detail is a per-fire free-form measurement SUFFIX (e.g. " (OSNR 11.20
	// dB)"), empty unless the firing site supplies it via overrides — so
	// templates use a bare {{.Detail}} and render cleanly when absent. The
	// override value carries its own leading separator because the catalog
	// validator (rightly) forbids {{if}} conditionals; a state-driven alarm
	// can thus carry the measurement that triggered it without a
	// per-quantity field explosion.
	"Detail": {},
	// IfAdminStatus is the state engine's admin status of IfIndex at fire
	// time as the IF-MIB integer, 1 or 2, so it can fill the typed
	// ifAdminStatus varbind of a link trap. The syslog twin spells it
	// up(1) or down(2).
	"IfAdminStatus": {},
}

// TrapVarbindType identifies the ASN.1 application type used when encoding
// a varbind's value on the wire. Parsed from the catalog JSON "type" field.
type TrapVarbindType string

const (
	TrapVTInteger     TrapVarbindType = "integer"
	TrapVTOctetString TrapVarbindType = "octet-string"
	TrapVTOID         TrapVarbindType = "oid"
	TrapVTCounter32   TrapVarbindType = "counter32"
	TrapVTGauge32     TrapVarbindType = "gauge32"
	TrapVTTimeTicks   TrapVarbindType = "timeticks"
	TrapVTCounter64   TrapVarbindType = "counter64"
	TrapVTIPAddress   TrapVarbindType = "ipaddress"
)

// trapVarbindTypes is THE enumeration of the vocabulary, and the single place
// the accept-set is written down. compileEntry validates against it through
// validTrapVarbindType, and every consumer that needs to iterate the vocabulary
// — today snmp_trap_poll_type_agreement_test.go's probe table — drives off it
// too, rather than restating the list.
//
// It used to be an inline `case` list in compileEntry, which meant a second
// enumeration elsewhere agreed with it only on the day it was written. That is
// exactly how validateDottedOID drifted from encodeOID (nl6#539), and here the
// consequence is quieter: a ninth type added to the loader alone leaves the
// nl6#593 guard's probe table short, and every varbind of that type is reported
// as an encoder failure instead of being compared.
var trapVarbindTypes = []TrapVarbindType{
	TrapVTInteger, TrapVTOctetString, TrapVTOID, TrapVTCounter32,
	TrapVTGauge32, TrapVTTimeTicks, TrapVTCounter64, TrapVTIPAddress,
}

// validTrapVarbindType reports whether the catalog loader accepts this type.
// encodeVarbindTyped must have a case for every type it admits; that pairing is
// pinned by TestEveryTrapVarbindTypeIsProbeable, which drives off this table
// and requires each entry to encode at a distinct tag.
func validTrapVarbindType(t TrapVarbindType) bool {
	for _, v := range trapVarbindTypes {
		if v == t {
			return true
		}
	}
	return false
}

// trapVarbindJSON is the on-disk shape of a single catalog varbind entry.
// Templates in `oid` and `value` are resolved per-fire.
type trapVarbindJSON struct {
	OID   string          `json:"oid"`
	Type  TrapVarbindType `json:"type"`
	Value string          `json:"value"`
}

// catalogEntryJSON is the on-disk shape of one trap catalog entry.
type catalogEntryJSON struct {
	Name               string            `json:"name"`
	SnmpTrapOID        string            `json:"snmpTrapOID"`
	SnmpTrapEnterprise string            `json:"snmpTrapEnterprise,omitempty"`
	Weight             int               `json:"weight"`
	Role               string            `json:"role,omitempty"`
	Varbinds           []trapVarbindJSON `json:"varbinds"`
}

// trapCatalogJSON is the on-disk shape of the whole catalog file.
// The "comment" field (if present) is ignored so authors can annotate files.
// The "extends" field is meaningful only on per-type catalog files — it
// controls whether the per-type catalog merges on top of the universal
// fallback (nil/true) or fully replaces it for that device type (false).
// Universal catalogs ignore this field.
type trapCatalogJSON struct {
	Comment string             `json:"comment,omitempty"`
	Extends *bool              `json:"extends,omitempty"`
	Traps   []catalogEntryJSON `json:"traps"`
}

// VarbindTemplate is one parsed, template-compiled varbind. Templates for OID
// and Value are pre-compiled at catalog load so Resolve runs in microseconds
// even under 30k-device / 1000 tps load.
type VarbindTemplate struct {
	Type     TrapVarbindType
	OIDTmpl  *template.Template
	ValTmpl  *template.Template
	rawOID   string // for error messages
	rawValue string
}

// CatalogEntry is one parsed trap in the catalog. Weight defaults to 1 when
// omitted from JSON; Pick is weight-biased random selection.
//
// SnmpTrapEnterprise is the OPTIONAL value for the `snmpTrapEnterprise.0`
// varbind (OID 1.3.6.1.6.3.1.1.4.3.0) from SNMPv2-MIB §10. When non-empty,
// the encoder auto-prepends this varbind after the two mandatory
// (`sysUpTime.0`, `snmpTrapOID.0`) and before the body varbinds. Empty
// means the varbind is not emitted — backward-compatible with catalogs
// authored before this field existed.
type CatalogEntry struct {
	Name               string
	SnmpTrapOID        string
	SnmpTrapEnterprise string
	Weight             int
	Role               string // "" or one of catalogRoles (correlate-state-notifications)
	Varbinds           []VarbindTemplate

	// fromOverlay marks an entry that came from a per-type overlay (set in
	// MergeOverlay). EntriesByRole uses it for vendor-wins selection: when a
	// device's catalog has overlay entries for a role, the universal (base)
	// entries for that role are suppressed.
	fromOverlay bool

	// oversized marks an entry whose dry-rendered notification exceeds the
	// datagram budget. Such an entry stays in the catalog but is excluded from
	// BOTH weighted-random Pick and role-driven firing, and is named once at
	// startup (nl6#487, design D2).
	//
	// Disabled rather than rejected because the budget derives from linkMTU,
	// which `-datagram-mtu` makes operator-settable. Failing the load would
	// make any MTU below ~1004 refuse to boot on nl6's own shipped optical
	// catalogs — a situation the operator can fix neither by editing the
	// embedded catalog nor by changing the network.
	oversized bool

	// pre holds the entry's constant BER fragments, folded once by
	// precomputeEntry at compile time (see trap_precompute.go). Read-only
	// after construction, so the trap worker pool shares it without locking.
	// Nil is legal — the fast encoder falls back to encoding every OID inline.
	pre *preEncodedEntry
}

// Catalog is the whole parsed trap catalog plus cached weight metadata for Pick.
// Immutable after load; safe for concurrent read from every device.
//
// Extends is meaningful only on per-type catalogs: true (the default when
// the JSON field is absent) means "merge on top of universal"; false means
// "replace universal for this type entirely". Universal catalogs carry this
// field but the value is not consulted by the caller.
type Catalog struct {
	Entries     []*CatalogEntry
	ByName      map[string]*CatalogEntry
	Extends     bool
	cumulativeW []int // cumulativeW[i] = sum(Weight[0..i]) over ALL entries; load-validation
	totalWeight int

	// Schedulable subset: untagged entries only. Role-tagged entries fire from
	// state transitions, never the Poisson scheduler, so Pick draws from these.
	// schedTotalWeight MAY be zero (an all-role-tagged catalog) without making
	// the catalog invalid — Pick simply returns nil (a no-op tick).
	schedEntries     []*CatalogEntry
	schedCumulativeW []int
	schedTotalWeight int
}

// TemplateCtx is the data handed to text/template when Resolve evaluates
// per-fire. Matches the twelve-field vocabulary in allowedTemplateFields.
// Shared field set with SyslogTemplateCtx (design.md §D3 — unified vocab).
type TemplateCtx struct {
	IfIndex       int
	IfName        string // ifDescr.<IfIndex> or synthesised `GigabitEthernet0/<N>`
	Uptime        uint32 // 1/100s ticks since device start
	Now           int64  // Unix epoch seconds
	DeviceIP      string // dotted-quad
	SysName       string // device's sysName.0
	Model         string // human-readable model from slug → label
	Serial        string // `SN<hex>` synthesised from device IP
	ChassisID     string // MAC-style chassis ID synthesised from device IP
	NowLocal      string // fire time, local "2006-01-02 15:04:05"
	Detail        string // per-fire self-delimiting measurement suffix; empty unless overridden
	IfAdminStatus string // admin status of IfIndex at fire time, 1 or 2
}

// Varbind is one resolved (templates evaluated) varbind ready for the encoder.
type Varbind struct {
	OID   string
	Type  TrapVarbindType
	Value string
}

// LoadEmbeddedCatalog parses the universal catalog compiled into the binary
// via //go:embed. The feature works out-of-box — no -trap-catalog flag or
// filesystem access is needed for the default catalog.
func LoadEmbeddedCatalog() (*Catalog, error) {
	data, err := embeddedCatalogFS.ReadFile(embeddedCatalogPath)
	if err != nil {
		return nil, fmt.Errorf("trap catalog: embedded read failed: %w", err)
	}
	return parseCatalog(data, "<embedded "+embeddedCatalogPath+">")
}

// LoadCatalogFromFile parses a user-supplied catalog file. When used as the
// `-trap-catalog` override target, this replaces the entire catalog surface
// (universal + any per-type overlays) for all devices.
func LoadCatalogFromFile(path string) (*Catalog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("trap catalog: reading %q: %w", path, err)
	}
	return parseCatalog(data, path)
}

// ScanPerTypeTrapCatalogs walks resourceDir for `<slug>/traps.json` files and
// returns a map keyed by device-type slug. Each map value is the MERGED
// catalog for that slug — already layered on top of `universal` when the
// per-type file declares (or defaults to) `extends: true`, or a pure
// replacement when `extends: false`. Slugs without a `traps.json` file do not
// appear in the returned map; callers fall through to the universal fallback
// for those.
//
// Returns a non-nil empty map when resourceDir does not exist; that state is
// not an error (matches the existing SNMP-resource loader's tolerance of
// missing per-type directories).
func ScanPerTypeTrapCatalogs(universal *Catalog, resourceDir string) (map[string]*Catalog, error) {
	result := make(map[string]*Catalog)
	entries, err := os.ReadDir(resourceDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// Missing resource tree is only a no-op when nothing else
			// in the simulator cares about it (e.g. fully-embedded
			// scenarios). Log a warning so operators running out of a
			// directory that expected `resources/` aren't left
			// wondering why per-type overlays never load.
			log.Printf("trap catalog scan: resource dir %q not found — per-type overlays disabled",
				resourceDir)
			return result, nil
		}
		if errors.Is(err, fs.ErrPermission) {
			log.Printf("trap catalog scan: permission denied reading %q — per-type overlays disabled",
				resourceDir)
			return result, nil
		}
		return nil, fmt.Errorf("trap catalog scan: reading %q: %w", resourceDir, err)
	}
	// permissionLoggedThisScan caps the inner permission-denied log to
	// one line per scan. If an operator has a systematic perms mismatch
	// (e.g., every resources/<slug>/ owned by another user) the naive
	// per-entry log would spam 28+ lines at startup per feature.
	permissionLoggedThisScan := false
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		// Normalise to lowercase so the catalog key matches what
		// `resourceDirName` (used by deviceTypesByIP) produces. The
		// repo ships lowercase dir names today but we don't want a
		// mixed-case addition to silently miss the overlay.
		slug := strings.ToLower(entry.Name())
		// Skip the reserved _common dir — its content is embedded via go:embed
		// and must not be reloaded from disk as a per-type overlay.
		if strings.HasPrefix(slug, "_") {
			continue
		}
		path := filepath.Join(resourceDir, entry.Name(), "traps.json")
		info, err := os.Stat(path)
		if err != nil {
			// Permission-denied is operator-visible — log it so a
			// misconfigured per-type file doesn't silently fall back
			// to the universal catalog without any signal. Log once
			// per scan to avoid spam when the whole tree is locked.
			if errors.Is(err, fs.ErrPermission) && !permissionLoggedThisScan {
				log.Printf("trap catalog scan: permission denied on %q — per-type overlay for %q skipped (further permission errors this scan suppressed)",
					path, slug)
				permissionLoggedThisScan = true
			}
			continue
		}
		if info.IsDir() {
			continue
		}
		perType, err := LoadCatalogFromFile(path)
		if err != nil {
			return nil, fmt.Errorf("per-type trap catalog %q: %w", slug, err)
		}
		if perType.Extends {
			result[slug] = universal.MergeOverlay(perType)
		} else {
			result[slug] = perType
		}
	}
	return result, nil
}

// parseCatalog is the shared body of the two Load* helpers. Source is used
// in error messages only.
func parseCatalog(data []byte, source string) (*Catalog, error) {
	var doc trapCatalogJSON
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("trap catalog: parsing %s: %w", source, err)
	}
	if len(doc.Traps) == 0 {
		return nil, fmt.Errorf("trap catalog: %s has no entries", source)
	}

	cat := &Catalog{
		Entries: make([]*CatalogEntry, 0, len(doc.Traps)),
		ByName:  make(map[string]*CatalogEntry, len(doc.Traps)),
		Extends: doc.Extends == nil || *doc.Extends, // default true when JSON omits the field
	}
	for i, raw := range doc.Traps {
		entry, err := compileEntry(raw, source, i)
		if err != nil {
			return nil, err
		}
		if _, dup := cat.ByName[entry.Name]; dup {
			return nil, fmt.Errorf("trap catalog: %s entry %d: duplicate name %q", source, i, entry.Name)
		}
		cat.Entries = append(cat.Entries, entry)
		cat.ByName[entry.Name] = entry
	}

	if err := cat.recomputeWeights(); err != nil {
		return nil, fmt.Errorf("trap catalog: %s %w", source, err)
	}
	return cat, nil
}

// recomputeWeights rebuilds cumulativeW and totalWeight from the current
// Entries slice. Called at parse time and after MergeOverlay. Returns an
// error when the total weight is non-positive (catalog contains no pickable
// entries) because Pick would infinitely select nothing otherwise.
func (c *Catalog) recomputeWeights() error {
	running := 0
	c.cumulativeW = make([]int, len(c.Entries))
	for i, e := range c.Entries {
		running += e.Weight
		c.cumulativeW[i] = running
	}
	c.totalWeight = running
	if c.totalWeight <= 0 {
		return fmt.Errorf("total weight must be > 0")
	}
	// Build the schedulable subset (untagged entries). A zero schedulable total
	// is allowed — an all-role-tagged catalog still loads; its link entries fire
	// from state transitions and Pick is a no-op.
	c.schedEntries = c.schedEntries[:0]
	c.schedCumulativeW = c.schedCumulativeW[:0]
	sched := 0
	for _, e := range c.Entries {
		if e.Role != "" || e.oversized {
			continue
		}
		sched += e.Weight
		c.schedEntries = append(c.schedEntries, e)
		c.schedCumulativeW = append(c.schedCumulativeW, sched)
	}
	c.schedTotalWeight = sched
	return nil
}

// EntriesByRole returns the entries a state transition of the given role SHALL
// fire, applying vendor-wins-per-role: if the catalog has any per-type overlay
// entries for the role, only those are returned (the universal entries for that
// role are suppressed); otherwise the base (universal) entries are returned.
// Returns nil for an empty role or no match.
func (c *Catalog) EntriesByRole(role string) []*CatalogEntry {
	if c == nil || role == "" {
		return nil
	}
	var overlay, base []*CatalogEntry
	for _, e := range c.Entries {
		if e.Role != role {
			continue
		}
		// An oversized entry is excluded here as well as from Pick. Filtering
		// only Pick would leave an oversized linkDown firing on every
		// oper-status transition and failing at encode — converting a single
		// startup warning into a per-transition failure (nl6#487, design D2).
		if e.oversized {
			continue
		}
		if e.fromOverlay {
			overlay = append(overlay, e)
		} else {
			base = append(base, e)
		}
	}
	if len(overlay) > 0 {
		return overlay
	}
	return base
}

// worstCaseDetail is the longest {{.Detail}} the simulator itself produces, used
// by the load-time size check. The optical alarm manager formats it as
// " (OSNR %.2f dB)" (optical_alarm_manager.go); this is that shape at its widest
// plausible value, with a little slack. A REST varbindOverrides Detail can
// exceed it — that is the fire-time guard's job, not this one's.
const worstCaseDetail = " (OSNR -999.99 dB)"

// dryRenderCommunity is the community string the load-time size check renders
// with. It is the shipped default; a per-device community set via
// -trap-community or the REST `community` field can be longer, adding
// len(community)-len("public") bytes at fire time. Not bounded here because the
// per-device configs do not exist yet at catalog load — the encode guard covers
// it, and over-reserving would disable entries that are fine in practice.
const dryRenderCommunity = "public"

// ApplySizeBudget dry-renders every entry and marks any whose encoded
// notification exceeds `budget` as unschedulable, returning a description of
// each one disabled (empty when none were). Weight metadata is recomputed so
// the disabled entries drop out of Pick immediately.
//
// The budget is a PARAMETER, not a read of the package-level maxTrapPDU, so a
// caller cannot accidentally size-check a catalog before `-datagram-mtu` has
// been applied. Three bugs in this family came from a value computed in one
// place and consumed in another (nl6#486, nl6#490, and this one); passing it in
// puts the dependency where a reader can see it (design D5).
//
// Rendering uses a worst-case context, INCLUDING a worst-case Detail.
//
// An earlier version rendered Detail empty, on the reasoning that it is
// per-fire free-form with no worst case. That was wrong for the content that
// actually ships: all four Ciena optical alarms interpolate {{.Detail}}, and
// the alarm manager fills it with a bounded string (" (OSNR %.2f dB)", see
// optical_alarm_manager.go). Rendering it empty let opticalPreFecS[DF]Raise
// pass the load check at 985 B and then fail at fire time at 1011 B — the exact
// per-fire failure this check exists to convert into one startup warning.
//
// Worse, it split a Raise/Clear pair: the Clear entries carry longer literal
// text, so they were disabled at load while their Raise counterparts were not.
// A collector can then receive a degrade raise whose matching clear never
// arrives, leaving a stuck alarm — an outcome worse than disabling both.
//
// What this still cannot bound, by construction: a per-device `community`
// longer than the default and a REST `varbindOverrides` Detail. Both are known
// only at fire time, so the encode guard remains the backstop for them. The
// check is a best-effort early warning for STATIC content, not a guarantee.
//
// THE SIZE DEPENDS ON THE FLEET'S WIRE FORMAT, which is why the measurement is
// a PARAMETER (nl6#98). This function used to dry-render with
// encodeV2cNotificationFast unconditionally while the fire path encoded whatever
// -trap-snmp-version selected, and under v3 the USM envelope adds ~91 bytes to
// every entry. Measured on the shipped Ciena catalog at authPriv/SHA1+AES:
// opticalPreFecSdClear load-checks at 1000 B and fires at 1091 B. So for a
// budget anywhere in 1000..1090 a v3 fleet disabled NOTHING, logged NOTHING, and
// failed at EVERY fire into send_failures behind a sync.Once log line — the
// exact per-fire silence this check exists to convert into one startup warning,
// reintroduced one version later.
//
// ApplySizeBudget keeps the v2c measurement so its many callers and their
// assertions are unchanged; ApplySizeBudgetWith takes the sizer.
//
// Entries are DISABLED, never rejected — see the `oversized` field for why.
func (c *Catalog) ApplySizeBudget(budget int, source string) []string {
	return c.ApplySizeBudgetWith(budget, source, v2cDryRenderSizer())
}

// notificationSizer measures ONE resolved catalog entry the way the fleet's
// configured wire format will actually encode it.
//
// It returns the encoded length and the encoder's error. A sizer must report the
// WORST case for anything it cannot see: the v2c one renders at
// math.MaxUint32 for the request-id, and the v3 one additionally pins the msgID
// at its widest RFC 3412 value.
type notificationSizer func(e *CatalogEntry, vbs []Varbind, uptime uint32) (int, error)

// v2cDryRenderSizer measures through the shipped fast encoder — the same path a
// v2c fleet fires through, including its own maxTrapPDU guard, whose
// pduTooLargeError carries the real size when it refuses.
//
// It is ALSO what SNMPv1 is sized with, deliberately. A v1 Trap-PDU is strictly
// smaller than the v2c message for the same entry (it carries none of the three
// prepended varbinds), so the v2c figure over-estimates and can only disable an
// entry that would have fit. That is the behaviour v1 shipped with; sizing v1
// exactly would newly ENABLE entries, which is a wire change and not this one's.
func v2cDryRenderSizer() notificationSizer {
	scratch := make([]byte, 0, 65535)
	return func(e *CatalogEntry, vbs []Varbind, uptime uint32) (int, error) {
		pdu, err := encodeV2cNotificationFast(scratch[:0], ASN1_TRAP_V2C, dryRenderCommunity,
			math.MaxUint32, e.pre, e.SnmpTrapOID, e.SnmpTrapEnterprise, uptime, vbs)
		return len(pdu), err
	}
}

// dryRenderV3DeviceIP is the address the v3 sizer's probe encoder is built from.
//
// ANY IPv4 GIVES THE SAME ANSWER, and that is a property rather than an
// assumption: snmpv3TrapEngineID is 11 octets for every IPv4 (4 PEN + 1 format +
// 6 MAC), the user name is fleet-wide, the digest is 12 octets and the salt is
// 8, so no per-device value changes the encoded LENGTH.
// TestV3SizerIsIndependentOfTheProbeDevice pins it.
var dryRenderV3DeviceIP = net.IPv4(10, 42, 0, 1)

// v3DryRenderSizer measures through a real SNMPv3TrapEncoder at the fleet's
// configured security level — never through an estimate of what USM adds. Every
// bug in this family was a predicted size disagreeing with an emitted one
// (nl6#489's rule, applied here).
//
// THE msgID IS PINNED AT ITS WIDEST. RFC 3412 types it INTEGER (0..2^31-1), so
// its BER content is 1..4 octets and a device's own counter walks across that
// boundary during its life. Measuring at a small msgID would understate every
// entry by up to 3 bytes, which is the same off-by-a-few that made the load
// check render Detail empty and split a Raise/Clear pair.
func v3DryRenderSizer(cfg TrapV3Config) (notificationSizer, error) {
	enc, err := NewSNMPv3TrapEncoder(dryRenderV3DeviceIP, cfg)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 65535)
	return func(e *CatalogEntry, vbs []Varbind, uptime uint32) (int, error) {
		// Add(1) lands on the mask itself, 0x7FFFFFFF — four content octets,
		// the widest a legal msgID encodes to.
		enc.nextMsgID.Store(snmpv3MsgIDMask - 1)
		n, err := enc.EncodeTrap("", math.MaxUint32, e.SnmpTrapOID, e.SnmpTrapEnterprise, uptime, vbs, buf)
		return n, err
	}, nil
}

// trapWorstCaseCtx is the context the load check renders every entry against:
// each field at the widest value a device serves, except SysName. A caller may
// give a name of up to maxDisplayStringOctets octets. Sizing that name would
// disable a custom entry that fits the name assumed before a caller could
// choose one, so the check keeps it, and a device given a longer name fails
// such an entry at fire time, counted in send_failures. No shipped entry grows
// with the name (TestShippedTrapCatalogsDoNotGrowWithTheSysName).
func trapWorstCaseCtx() TemplateCtx {
	return TemplateCtx{
		IfIndex:       2147483647,
		IfName:        "GigabitEthernet0/2147483647",
		Uptime:        4294967295,
		Now:           time.Now().Unix(),
		DeviceIP:      "255.255.255.255",
		SysName:       "device-with-a-fairly-long-system-name-0000",
		Model:         "Ciena Waveserver 5",
		Serial:        "SNffffffff",
		ChassisID:     "02:42:ff:ff:ff:ff",
		NowLocal:      "2026-12-31 23:59:59",
		Detail:        worstCaseDetail,
		IfAdminStatus: "2",
	}
}

// ApplySizeBudgetWith is ApplySizeBudget with the measurement supplied.
func (c *Catalog) ApplySizeBudgetWith(budget int, source string, size notificationSizer) []string {
	if c == nil || budget <= 0 || size == nil {
		return nil
	}
	ctx := trapWorstCaseCtx()
	var disabled []string
	for _, e := range c.Entries {
		vbs, err := e.Resolve(ctx, nil)
		if err != nil {
			// A template that cannot render is a load-time schema problem the
			// parser already rejects; if one reaches here, leave it alone and
			// let the fire path report it rather than silently disabling it.
			continue
		}
		// math.MaxUint32 for the request ID: the fire path uses a monotonically
		// growing counter, and appendInteger spends 5 content bytes past
		// 0x7FFFFFFF against 1 for a small value. Rendering with 1 understated
		// every entry by 4 bytes. See notificationSizer.
		encodedLen, err := size(e, vbs, ctx.Uptime)
		if err == nil && encodedLen <= budget {
			continue
		}
		e.oversized = true

		// The encoder's own guard fires before this budget comparison whenever
		// budget == maxTrapPDU — which is the PRODUCTION wiring, so the error
		// path is normal here, not an edge case. On that path the size reports
		// 0 and the operator's only diagnostic reads
		// "0 B > 972 B budget", which says nothing about how far over the entry
		// is or what MTU would admit it. Recover the real size from the typed
		// error (nl6#487 review).
		var tooLarge *pduTooLargeError
		if errors.As(err, &tooLarge) {
			disabled = append(disabled, fmt.Sprintf(
				"%s/%s (%d B, over the %d B budget by %d B; needs -datagram-mtu >= %d)",
				source, e.Name, tooLarge.size, budget, tooLarge.size-budget,
				tooLarge.size+ipv4HeaderBytes+udpHeaderBytes))
			continue
		}
		if err != nil {
			disabled = append(disabled, fmt.Sprintf("%s/%s (%v; budget %d B)", source, e.Name, err, budget))
			continue
		}
		disabled = append(disabled, fmt.Sprintf(
			"%s/%s (%d B, over the %d B budget by %d B; needs -datagram-mtu >= %d)",
			source, e.Name, encodedLen, budget, encodedLen-budget,
			encodedLen+ipv4HeaderBytes+udpHeaderBytes))
	}
	if len(disabled) > 0 {
		// Ignore the error: a non-positive TOTAL weight is impossible here
		// because oversized entries keep their weight in the full tally; only
		// the schedulable subset shrinks, and an empty one is legal.
		_ = c.recomputeWeights()
	}
	return disabled
}

// MergeOverlay returns a new Catalog that is the name-based overlay of `overlay`
// on top of `c` (the universal base). Entries whose names appear in `overlay`
// replace the same-named entries in `c`; entries whose names are unique to
// `overlay` are appended; entries present only in `c` carry through unchanged.
// The returned catalog's weight metadata is recomputed across the merged set.
//
// Neither `c` nor `overlay` is mutated — both remain valid standalone catalogs
// after the call. `overlay.Extends` is not consulted here; callers decide
// whether to merge based on that flag before invoking MergeOverlay.
func (c *Catalog) MergeOverlay(overlay *Catalog) *Catalog {
	if c == nil {
		return overlay
	}
	if overlay == nil || len(overlay.Entries) == 0 {
		// Return a shallow copy so callers can treat the result as an
		// independent catalog (same semantics as the merge path).
		out := &Catalog{
			Entries: append([]*CatalogEntry(nil), c.Entries...),
			ByName:  make(map[string]*CatalogEntry, len(c.Entries)),
			Extends: true,
		}
		for _, e := range out.Entries {
			out.ByName[e.Name] = e
		}
		if err := out.recomputeWeights(); err != nil {
			// The base catalog (`c`) already passed parseCatalog's
			// weight check, so this is essentially impossible. Log
			// defensively rather than silently emit a dud catalog
			// that would trip Pick on division-by-zero.
			log.Printf("trap catalog: MergeOverlay(empty overlay) produced invalid weights: %v", err)
		}
		return out
	}

	merged := &Catalog{
		Entries: make([]*CatalogEntry, 0, len(c.Entries)+len(overlay.Entries)),
		ByName:  make(map[string]*CatalogEntry, len(c.Entries)+len(overlay.Entries)),
		Extends: true,
	}
	// Walk the base first so base ordering is preserved for same-name
	// overrides; then append overlay-only entries.
	for _, e := range c.Entries {
		if override, replaced := overlay.ByName[e.Name]; replaced {
			override.fromOverlay = true
			merged.Entries = append(merged.Entries, override)
			merged.ByName[override.Name] = override
		} else {
			merged.Entries = append(merged.Entries, e)
			merged.ByName[e.Name] = e
		}
	}
	for _, e := range overlay.Entries {
		if _, already := merged.ByName[e.Name]; already {
			continue
		}
		e.fromOverlay = true
		merged.Entries = append(merged.Entries, e)
		merged.ByName[e.Name] = e
	}
	if err := merged.recomputeWeights(); err != nil {
		// A merged total-weight of zero means Pick would infinitely
		// select nothing (or panic on rand.Intn(0)). Both base and
		// overlay passed load-time validation individually, so this
		// can only happen with pathological same-name overrides that
		// replace every positive-weight entry with zero-weight ones.
		// Surface it rather than ship a silently broken catalog.
		log.Printf("trap catalog: MergeOverlay produced invalid weights: %v", err)
	}
	return merged
}

// compileEntry validates and compiles one catalog entry. Rejects reserved
// varbind OIDs (design.md §D10) and templates that reference fields outside
// the allowed four (spec: "Unknown template field rejected").
func compileEntry(raw catalogEntryJSON, source string, idx int) (*CatalogEntry, error) {
	if raw.Name == "" {
		return nil, fmt.Errorf("trap catalog: %s entry %d: name is required", source, idx)
	}
	if raw.SnmpTrapOID == "" {
		return nil, fmt.Errorf("trap catalog: %s entry %q: snmpTrapOID is required", source, raw.Name)
	}
	// Structurally validated like snmpTrapEnterprise. This field is the
	// notification's IDENTITY: it becomes the snmpTrapOID.0 varbind, so an
	// unencodable value here does not merely mistype one binding, it makes
	// every trap from this entry unidentifiable. Emptiness was the only check
	// before nl6#539.
	if err := validateDottedOID(raw.SnmpTrapOID, raw.Name, "snmpTrapOID"); err != nil {
		return nil, fmt.Errorf("trap catalog: %s %v", source, err)
	}
	weight := raw.Weight
	if weight == 0 {
		weight = 1 // OQ#1: default weight = 1
	}
	if weight < 0 {
		return nil, fmt.Errorf("trap catalog: %s entry %q: weight must be non-negative", source, raw.Name)
	}

	if !validRole(raw.Role) {
		return nil, fmt.Errorf("trap catalog: %s entry %q: unknown role %q (allowed: %s)",
			source, raw.Name, raw.Role, strings.Join(catalogRoles(), ", "))
	}
	entry := &CatalogEntry{
		Name:        raw.Name,
		SnmpTrapOID: strings.TrimPrefix(raw.SnmpTrapOID, "."),
		Weight:      weight,
		Role:        raw.Role,
		Varbinds:    make([]VarbindTemplate, 0, len(raw.Varbinds)),
	}
	// Warn (non-fatal) when an entry reports a device event but carries no
	// role: it fires from the scheduler, so a collector sees a link change or a
	// restart that did not happen, and no event of the device fires it.
	if raw.Role == "" {
		if st, ok := stateTrapOIDs[entry.SnmpTrapOID]; ok {
			log.Printf("trap catalog: %s entry %q has the %s snmpTrapOID but no \"role\": "+
				"it will fire at random from the scheduler; add \"role\":%q to stop that",
				source, raw.Name, st.name, st.role)
		}
	}
	// The optional snmpTrapEnterprise.0 value must be a well-formed dotted-
	// decimal OID and must not collide with OIDs the encoder auto-prepends.
	// Format check runs first so the operator sees a specific message about
	// the format gap (".", whitespace, single-arc, trailing-dot, etc.) rather
	// than a reserved-OID error that never fires for malformed input.
	if raw.SnmpTrapEnterprise != "" {
		entry.SnmpTrapEnterprise = strings.TrimPrefix(raw.SnmpTrapEnterprise, ".")
		if err := validateDottedOID(entry.SnmpTrapEnterprise, raw.Name, "snmpTrapEnterprise"); err != nil {
			return nil, fmt.Errorf("trap catalog: %s %w", source, err)
		}
		switch entry.SnmpTrapEnterprise {
		case oidSysUpTime0, oidSnmpTrapOID0, oidSnmpTrapEnterprise0:
			return nil, fmt.Errorf("trap catalog: %s entry %q: snmpTrapEnterprise value %s "+
				"is a reserved OID — the field should hold an enterprise OID reflecting "+
				"the notification type, typically the parent of snmpTrapOID",
				source, raw.Name, raw.SnmpTrapEnterprise)
		}
	}
	for j, vb := range raw.Varbinds {
		if err := validateVarbindOID(vb.OID, raw.Name, j); err != nil {
			return nil, err
		}
		if vb.Type == "" {
			return nil, fmt.Errorf("trap catalog: %s entry %q varbind %d: type is required", source, raw.Name, j)
		}
		if !validTrapVarbindType(vb.Type) {
			return nil, fmt.Errorf("trap catalog: %s entry %q varbind %d: unknown type %q",
				source, raw.Name, j, vb.Type)
		}
		if err := validateTemplateFields(vb.OID, raw.Name, j, "oid"); err != nil {
			return nil, err
		}
		if err := validateTemplateFields(vb.Value, raw.Name, j, "value"); err != nil {
			return nil, err
		}

		oidTmpl, err := template.New(raw.Name + ".vb" + fmt.Sprint(j) + ".oid").Parse(vb.OID)
		if err != nil {
			return nil, fmt.Errorf("trap catalog: %s entry %q varbind %d: oid template parse: %w",
				source, raw.Name, j, err)
		}
		valTmpl, err := template.New(raw.Name + ".vb" + fmt.Sprint(j) + ".value").Parse(vb.Value)
		if err != nil {
			return nil, fmt.Errorf("trap catalog: %s entry %q varbind %d: value template parse: %w",
				source, raw.Name, j, err)
		}

		entry.Varbinds = append(entry.Varbinds, VarbindTemplate{
			Type:     vb.Type,
			OIDTmpl:  oidTmpl,
			ValTmpl:  valTmpl,
			rawOID:   vb.OID,
			rawValue: vb.Value,
		})
	}
	// Fold the entry's constant BER now that its varbinds are final. Must stay
	// last in compileEntry — precomputeEntry reads Varbinds.
	entry.pre = precomputeEntry(entry)
	return entry, nil
}

// validateVarbindOID rejects the reserved OIDs that the encoder prepends
// automatically. Accepts templates (anything containing "{{") as a pass — the
// reserved OIDs are literal strings, so a template'd OID cannot collide.
//
// snmpTrapEnterprise.0 is rejected in body varbinds because it has its own
// top-level catalog field (`snmpTrapEnterprise`); including it in body
// varbinds would produce a duplicate on the wire.
func validateVarbindOID(raw, entryName string, idx int) error {
	if strings.Contains(raw, "{{") {
		return nil
	}
	norm := strings.TrimPrefix(raw, ".")
	switch norm {
	case oidSysUpTime0, oidSnmpTrapOID0:
		return fmt.Errorf("trap catalog: entry %q varbind %d: OID %s is reserved "+
			"(sysUpTime.0 and snmpTrapOID.0 are prepended automatically by the encoder)",
			entryName, idx, raw)
	case oidSnmpTrapEnterprise0:
		return fmt.Errorf("trap catalog: entry %q varbind %d: OID %s is reserved — "+
			"use the entry-level `snmpTrapEnterprise` field instead of a body varbind",
			entryName, idx, raw)
	}

	// A literal varbind OID gets the same structural check as the entry-level
	// fields. It had none before nl6#539, so an unencodable one loaded and went
	// out as a degenerate empty NAME, which is a binding no manager can match.
	//
	// A TEMPLATED OID returned above cannot be checked here: it is rendered per
	// fire, and a REST varbindOverrides value can make it unencodable at that
	// point regardless of what the catalog says. That fire-time gap stays open;
	// see the fire-time paragraph in docs/reference/snmp-traps.md.
	return validateDottedOID(raw, entryName, fmt.Sprintf("varbind %d", idx))
}

// maxDottedOIDLen caps the length of every literal OID field routed through
// validateDottedOID: snmpTrapOID, snmpTrapEnterprise and literal body-varbind
// OIDs (nl6#539). Well under the UDP MTU budget and comfortably larger than
// any real OID. The encoder itself carries far longer bodies, so this cap is
// one of the places the catalog is deliberately stricter; see the function
// comment.
const maxDottedOIDLen = 256

// validateDottedOID rejects malformed literal dotted-decimal OIDs:
// empty strings, strings over maxDottedOIDLen, single-arc, trailing dot,
// empty arcs (consecutive dots), non-numeric characters, and anything
// encodeOID cannot represent. Used on every literal OID field: snmpTrapOID,
// snmpTrapEnterprise, and literal body varbinds via validateVarbindOID
// (a templated varbind bypasses it and renders per fire).
//
// The relation to the encoder is ONE-DIRECTIONAL, not an equivalence: the
// catalog never accepts what the encoder refuses (the direction nl6#539
// closed, since that is what ships a degenerate 06 00), but it stays
// deliberately stricter the other way. The digits-only walk rejects signed
// spellings such as "+1.3" that strconv.Atoi, and therefore encodeOID,
// accepts; maxDottedOIDLen rejects lengths the encoder can carry.
// FuzzCatalogOIDAgreement pins the implication, not two-way agreement.
func validateDottedOID(oid, entryName, field string) error {
	if oid == "" {
		return fmt.Errorf("entry %q %s: OID is empty", entryName, field)
	}
	if len(oid) > maxDottedOIDLen {
		return fmt.Errorf("entry %q %s: OID length %d exceeds max %d",
			entryName, field, len(oid), maxDottedOIDLen)
	}
	if strings.HasSuffix(oid, ".") {
		return fmt.Errorf("entry %q %s: OID %q has trailing dot", entryName, field, oid)
	}

	// A leading dot is a spelling, not a defect: encodeOID strips it, resource
	// files accept both forms, and compileEntry already normalises this field
	// before storing it. Without this the arc walk below saw an empty first arc
	// and rejected an OID the encoder accepts — one half of the drift nl6#539
	// is about.
	arcs := strings.Split(strings.TrimPrefix(oid, "."), ".")
	if len(arcs) < 2 {
		return fmt.Errorf("entry %q %s: OID %q must have at least two arcs",
			entryName, field, oid)
	}
	for _, arc := range arcs {
		if arc == "" {
			return fmt.Errorf("entry %q %s: OID %q has an empty arc",
				entryName, field, oid)
		}
		for _, r := range arc {
			if r < '0' || r > '9' {
				return fmt.Errorf("entry %q %s: OID %q contains non-numeric character %q",
					entryName, field, oid, r)
			}
		}
	}

	// Everything above is shape. This is the part that matters: ask the ENCODER
	// whether it can represent the OID, rather than re-deriving its rules.
	//
	// The checks above accepted OIDs encodeOID refuses — a first arc above 2, a
	// second arc above 39 when the first is 0 or 1 (which would ALIAS a higher
	// first arc), any arc past 2^32-1 — so a catalog could load an entry that
	// went on the wire as the degenerate 06 00. Two predicates that agreed on
	// the day they were written and drifted is exactly the failure nl6#529 cost
	// (encodeOID versus appendOID) and nl6#539 records here; the resource-file
	// guard was given the same treatment in nl6#544, and for the same reason.
	if !encodableAsOID(oid) {
		return fmt.Errorf("entry %q %s: OID %q is not one the encoder can represent: "+
			"the first arc must be 0, 1 or 2, the second no greater than 39 when the first "+
			"is 0 or 1, and every arc must fit 4294967295, as must the combined value "+
			"40*first+second of the first two arcs. It would go on the wire as a "+
			"degenerate empty OID", entryName, field, oid)
	}
	return nil
}

// validateTemplateFields finds every {{.Name}} reference in s and rejects any
// Name that isn't in allowedTemplateFields. The check runs at catalog load,
// BEFORE text/template parses — we want a clearer error message than the
// undefined-variable error text/template would produce at evaluation time.
func validateTemplateFields(s, entryName string, vbIdx int, which string) error {
	// Scan for `{{.Ident}}` tokens. We intentionally accept only the simple
	// field-access form; pipelines, functions, and ranges are out of grammar.
	rest := s
	for {
		open := strings.Index(rest, "{{")
		if open < 0 {
			return nil
		}
		close := strings.Index(rest[open:], "}}")
		if close < 0 {
			return fmt.Errorf("trap catalog: entry %q varbind %d %s: unterminated %q",
				entryName, vbIdx, which, "{{")
		}
		expr := strings.TrimSpace(rest[open+2 : open+close])
		if !strings.HasPrefix(expr, ".") {
			return fmt.Errorf("trap catalog: entry %q varbind %d %s: only simple field "+
				"access is allowed (e.g. {{.IfIndex}}); got %q",
				entryName, vbIdx, which, expr)
		}
		field := strings.TrimPrefix(expr, ".")
		if strings.ContainsAny(field, " \t\n|(){}") {
			return fmt.Errorf("trap catalog: entry %q varbind %d %s: only simple field "+
				"access is allowed (e.g. {{.IfIndex}}); got %q",
				entryName, vbIdx, which, expr)
		}
		if _, ok := allowedTemplateFields[field]; !ok {
			return fmt.Errorf("trap catalog: entry %q varbind %d %s: unknown template field "+
				"%q (allowed: IfIndex, IfName, Uptime, Now, DeviceIP, SysName, Model, Serial, ChassisID, NowLocal, Detail, IfAdminStatus)",
				entryName, vbIdx, which, field)
		}
		rest = rest[open+close+2:]
	}
}

// Pick selects a catalog entry via weighted-random draw. rnd must be non-nil.
func (c *Catalog) Pick(rnd *rand.Rand) *CatalogEntry {
	if c == nil || c.schedTotalWeight <= 0 {
		return nil // empty or all-role-tagged → no scheduler-driven trap
	}
	// Linear scan over the schedulable (untagged) subset: role-tagged entries
	// fire from state transitions, not the scheduler. Catalog sizes are small.
	r := rnd.Intn(c.schedTotalWeight)
	for i, cum := range c.schedCumulativeW {
		if r < cum {
			return c.schedEntries[i]
		}
	}
	return c.schedEntries[len(c.schedEntries)-1]
}

// Resolve evaluates the entry's templates against ctx and overrides, producing
// Varbinds ready for the PDU encoder. overrides, when non-nil, replace the
// corresponding fields in ctx (e.g. "IfIndex": "7" pins that field for the
// POST /api/v1/devices/{ip}/trap use-case).
func (e *CatalogEntry) Resolve(ctx TemplateCtx, overrides map[string]string) ([]Varbind, error) {
	return e.resolveWith(&ctx, overrides)
}

// resolveWith is Resolve that applies overrides to *ctx, so the caller sees
// the values the templates were resolved with.
func (e *CatalogEntry) resolveWith(ctx *TemplateCtx, overrides map[string]string) ([]Varbind, error) {
	if len(overrides) > 0 {
		if v, ok := overrides["IfIndex"]; ok {
			n, err := parseIntField(v, "IfIndex")
			if err != nil {
				return nil, err
			}
			ctx.IfIndex = n
		}
		if v, ok := overrides["Uptime"]; ok {
			n, err := parseIntField(v, "Uptime")
			if err != nil {
				return nil, err
			}
			ctx.Uptime = uint32(n)
		}
		if v, ok := overrides["Now"]; ok {
			n, err := parseIntField(v, "Now")
			if err != nil {
				return nil, err
			}
			ctx.Now = int64(n)
		}
		if v, ok := overrides["DeviceIP"]; ok {
			ctx.DeviceIP = v
		}
		if v, ok := overrides["IfName"]; ok {
			ctx.IfName = v
		}
		if v, ok := overrides["SysName"]; ok {
			ctx.SysName = v
		}
		if v, ok := overrides["Model"]; ok {
			ctx.Model = v
		}
		if v, ok := overrides["Serial"]; ok {
			ctx.Serial = v
		}
		if v, ok := overrides["ChassisID"]; ok {
			ctx.ChassisID = v
		}
		if v, ok := overrides["NowLocal"]; ok {
			ctx.NowLocal = v
		}
		if v, ok := overrides["Detail"]; ok {
			ctx.Detail = v
		}
		if v, ok := overrides["IfAdminStatus"]; ok {
			if v != "1" && v != "2" {
				return nil, fmt.Errorf("trap varbind override IfAdminStatus: expected 1 or 2, got %q", v)
			}
			ctx.IfAdminStatus = v
		}
		for k := range overrides {
			if _, ok := allowedTemplateFields[k]; !ok {
				return nil, fmt.Errorf("trap varbind override: unknown field %q", k)
			}
		}
	}

	out := make([]Varbind, 0, len(e.Varbinds))
	var buf bytes.Buffer
	for i, vt := range e.Varbinds {
		buf.Reset()
		if err := vt.OIDTmpl.Execute(&buf, *ctx); err != nil {
			return nil, fmt.Errorf("trap %q varbind %d oid resolve: %w", e.Name, i, err)
		}
		oid := buf.String()
		buf.Reset()
		if err := vt.ValTmpl.Execute(&buf, *ctx); err != nil {
			return nil, fmt.Errorf("trap %q varbind %d value resolve: %w", e.Name, i, err)
		}
		out = append(out, Varbind{
			OID:   oid,
			Type:  vt.Type,
			Value: buf.String(),
		})
	}
	return out, nil
}

func parseIntField(s, name string) (int, error) {
	// Tolerant parse: the HTTP body ships overrides as strings, but the
	// template fields are integers.
	var n int
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil {
		return 0, fmt.Errorf("trap varbind override %s: expected integer, got %q", name, s)
	}
	return n, nil
}
