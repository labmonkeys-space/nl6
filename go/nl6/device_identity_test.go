/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func f64(v float64) *float64 { return &v }

// Every refusal of the four identity fields is a 400 judged on the request
// alone, so each row names the message the caller reads.
func TestValidateCreateIdentity(t *testing.T) {
	long := strings.Repeat("a", maxDisplayStringOctets)
	for _, tc := range []struct {
		name string
		req  CreateDevicesRequest
		want string // "" accepts
	}{
		{name: "no identity, any count", req: CreateDevicesRequest{DeviceCount: 5}},
		{name: "name and location", req: CreateDevicesRequest{DeviceCount: 1, SysName: "LYO01-SWA01", Location: "Lyon, France"}},
		{name: "location with coordinates", req: CreateDevicesRequest{DeviceCount: 1, Location: "Lyon, France", Latitude: f64(45.764), Longitude: f64(4.8357)}},
		{name: "255 octets", req: CreateDevicesRequest{DeviceCount: 1, SysName: long, Location: long}},
		{name: "spaces and punctuation", req: CreateDevicesRequest{DeviceCount: 1, SysName: `core <1> & "edge"`}},
		{name: "coordinate bounds", req: CreateDevicesRequest{DeviceCount: 1, Location: "pole", Latitude: f64(-90), Longitude: f64(180)}},

		{name: "name with two devices", req: CreateDevicesRequest{DeviceCount: 2, SysName: "a"},
			want: "sys_name, location, latitude and longitude describe one device: device_count must be 1, got 2"},
		{name: "location with two devices", req: CreateDevicesRequest{DeviceCount: 2, Location: "Lyon"},
			want: "sys_name, location, latitude and longitude describe one device: device_count must be 1, got 2"},
		{name: "name too long", req: CreateDevicesRequest{DeviceCount: 1, SysName: long + "a"},
			want: "sys_name is 256 octets, at most 255 are allowed"},
		{name: "location too long", req: CreateDevicesRequest{DeviceCount: 1, Location: long + "a"},
			want: "location is 256 octets, at most 255 are allowed"},
		{name: "name with a newline", req: CreateDevicesRequest{DeviceCount: 1, SysName: "a\nb"},
			want: `sys_name must be printable ASCII (0x20 to 0x7E): byte 0x0a at offset 1`},
		{name: "name with a tab", req: CreateDevicesRequest{DeviceCount: 1, SysName: "a\tb"},
			want: `sys_name must be printable ASCII (0x20 to 0x7E): byte 0x09 at offset 1`},
		{name: "name not ASCII", req: CreateDevicesRequest{DeviceCount: 1, SysName: "Lyon-Saint-Exupéry"},
			want: `sys_name must be printable ASCII (0x20 to 0x7E): byte 0xc3 at offset 15`},
		{name: "location in UTF-8", req: CreateDevicesRequest{DeviceCount: 1, Location: "São Paulo, Brazil"}},
		{name: "location with DEL", req: CreateDevicesRequest{DeviceCount: 1, Location: "a\x7f"},
			want: `location must hold no control character: U+007F at offset 1`},
		{name: "location with a C1 control", req: CreateDevicesRequest{DeviceCount: 1, Location: "a\u0085"},
			want: `location must hold no control character: U+0085 at offset 1`},
		{name: "location with a newline", req: CreateDevicesRequest{DeviceCount: 1, Location: "a\nb"},
			want: `location must hold no control character: U+000A at offset 1`},
		{name: "location not UTF-8", req: CreateDevicesRequest{DeviceCount: 1, Location: "a\xffb"},
			want: `location must be valid UTF-8`},
		{name: "name spelled like an exception", req: CreateDevicesRequest{DeviceCount: 1, SysName: valueNoSuchObject},
			want: `sys_name "noSuchObject" is the name of an SNMP exception and would be served as one`},
		{name: "location spelled like an exception", req: CreateDevicesRequest{DeviceCount: 1, Location: valueEndOfMibView},
			want: `location "endOfMibView" is the name of an SNMP exception and would be served as one`},
		{name: "latitude alone", req: CreateDevicesRequest{DeviceCount: 1, Location: "x", Latitude: f64(1)},
			want: "latitude and longitude come as a pair"},
		{name: "longitude alone", req: CreateDevicesRequest{DeviceCount: 1, Location: "x", Longitude: f64(1)},
			want: "latitude and longitude come as a pair"},
		{name: "coordinates without location", req: CreateDevicesRequest{DeviceCount: 1, Latitude: f64(1), Longitude: f64(1)},
			want: "latitude and longitude need a location"},
		{name: "latitude out of range", req: CreateDevicesRequest{DeviceCount: 1, Location: "x", Latitude: f64(90.5), Longitude: f64(0)},
			want: "latitude must be between -90 and 90, got 90.5"},
		{name: "longitude out of range", req: CreateDevicesRequest{DeviceCount: 1, Location: "x", Latitude: f64(0), Longitude: f64(-180.5)},
			want: "longitude must be between -180 and 180, got -180.5"},
		{name: "the no-location string with coordinates", req: CreateDevicesRequest{DeviceCount: 1, Location: unknownLocationName, Latitude: f64(1), Longitude: f64(1)},
			want: `location "Unknown Location" is how a device with no location reports, and it reports no coordinates: omit latitude and longitude`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateCreateIdentity(&tc.req)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

// The handler answers the shape refusals with 400 before the batch runs.
func TestCreateDevicesHandler_IdentityRefusedWith400(t *testing.T) {
	sm := newCreateGateRESTManager(t)
	w := postCreateDevices(t, sm, `{"start_ip":"10.42.5.1","device_count":2,"resource_file":"gategood.json","sys_name":"LYO01-SWA01"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", w.Code, w.Body.String())
	}
	if got := decodeAPIResponse(t, w).Message; !strings.Contains(got, "device_count must be 1, got 2") {
		t.Errorf("message = %q", got)
	}
	if got := sm.deviceCreateTotal.Load(); got != 0 {
		t.Errorf("deviceCreateTotal = %v, want 0: the refusal must come before the batch", got)
	}
}

// A name a live device holds is a conflict with server state: 409, the name
// and its holder in the message, and no Retry-After, which is how a client
// tells it from the batch-in-progress 409.
func TestCreateDevicesHandler_HeldSysNameIs409(t *testing.T) {
	sm := newCreateGateRESTManager(t)
	holder := &DeviceSimulator{ID: "h", IP: net.IPv4(10, 42, 0, 7).To4(), sysName: "LYO01-SWA01"}
	sm.devices[holder.ID] = holder
	sm.deviceIPs[holder.IP.String()] = struct{}{}
	sm.indexDeviceByIP(holder)
	sm.sysNamesInUse = map[string]struct{}{"LYO01-SWA01": {}}

	w := postCreateDevices(t, sm, `{"start_ip":"10.42.5.1","device_count":1,"resource_file":"gategood.json","sys_name":"LYO01-SWA01"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body %s)", w.Code, w.Body.String())
	}
	if got, want := decodeAPIResponse(t, w).Message, `sys_name "LYO01-SWA01" is held by the device at 10.42.0.7`; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
	if ra := w.Header().Get("Retry-After"); ra != "" {
		t.Errorf("Retry-After = %q, want none", ra)
	}
	if _, held := sm.sysNamesInUse["LYO01-SWA01"]; !held {
		t.Error("the refusal released the holder's name")
	}
}

// A free name is claimed, and released again when the batch publishes no
// device: here the batch stops at the privilege check, past the claim.
func TestCreateDevicesHandler_UnpublishedClaimIsReleased(t *testing.T) {
	sm := newCreateGateRESTManager(t)
	w := postCreateDevices(t, sm, `{"start_ip":"10.42.5.1","device_count":1,"resource_file":"gategood.json","sys_name":"LYO01-SWA01"}`)
	if w.Code == http.StatusConflict || w.Code == http.StatusBadRequest {
		t.Fatalf("status = %d, the name was free (body %s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "root privileges required") {
		t.Fatalf("the batch did not reach the privilege check: %s", w.Body.String())
	}
	if _, held := sm.sysNamesInUse["LYO01-SWA01"]; held {
		t.Error("a batch that published no device left its claimed name reserved")
	}
}

// Replaying a manifest: the device already runs at the IP. The same name is
// the request it already satisfies; another name would be accepted and
// ignored, so it is refused.
func TestClaimSysNameAtAnExistingIP(t *testing.T) {
	ip := net.IPv4(10, 42, 5, 1).To4()
	newSM := func() *SimulatorManager {
		sm := newCreateGateManager()
		d := &DeviceSimulator{ID: "d", IP: ip, sysName: "LYO01-SWA01"}
		sm.devices[d.ID] = d
		sm.deviceIPs[ip.String()] = struct{}{}
		sm.indexDeviceByIP(d)
		sm.sysNamesInUse = map[string]struct{}{"LYO01-SWA01": {}}
		return sm
	}

	sm := newSM()
	if err := sm.claimSysName("LYO01-SWA01", ip); err != nil {
		t.Fatalf("same name at the same IP: %v", err)
	}
	sm.releaseUnpublishedSysName("LYO01-SWA01", ip)
	if _, held := sm.sysNamesInUse["LYO01-SWA01"]; !held {
		t.Error("the release dropped the name of the device that holds it")
	}

	sm = newSM()
	err := sm.claimSysName("LYO01-SWA02", ip)
	var conflict *sysNameConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("other name at the same IP: err=%v, want a sysNameConflictError", err)
	}
	if want := `a device already runs at 10.42.5.1 with sys_name "LYO01-SWA01", not "LYO01-SWA02"`; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if _, held := sm.sysNamesInUse["LYO01-SWA02"]; held {
		t.Error("a refused claim reserved the name")
	}
}

// A replay finds the name held by the device at the address and claims
// nothing new. A single DELETE does not take the create gate, so it can remove
// that device and release the name before the batch reaches the address; the
// batch then creates a new device there. The name must be reserved for it, and
// released only if that device is not published.
func TestReplayRacingDeleteKeepsTheNameReserved(t *testing.T) {
	origDelete := deleteDeviceTunInterfaces
	t.Cleanup(func() { deleteDeviceTunInterfaces = origDelete })
	deleteDeviceTunInterfaces = func(*SimulatorManager, []string) error { return nil }
	prevManager := manager
	manager = nil
	t.Cleanup(func() { manager = prevManager })

	ip := net.IPv4(10, 42, 5, 1).To4()
	for _, published := range []bool{true, false} {
		sm := newCreateGateManager()
		old := &DeviceSimulator{ID: "old", IP: ip, sysName: "LYO01-SWA01", tunIface: &TunInterface{Name: "sim1"}, running: true}
		sm.devices[old.ID] = old
		sm.deviceIPs[ip.String()] = struct{}{}
		sm.indexDeviceByIP(old)
		sm.sysNamesInUse = map[string]struct{}{"LYO01-SWA01": {}}

		if err := sm.claimSysName("LYO01-SWA01", ip); err != nil {
			t.Fatalf("replay: %v", err)
		}
		if err := sm.DeleteDevice(old.ID); err != nil {
			t.Fatalf("DeleteDevice: %v", err)
		}
		name, _ := sm.seedIdentity(&ExportSeed{SysName: "LYO01-SWA01"})
		if _, held := sm.sysNamesInUse[name]; !held {
			t.Fatalf("published=%v: the device created after the DELETE serves %q, which no reservation protects", published, name)
		}
		if published {
			fresh := &DeviceSimulator{ID: "new", IP: ip, sysName: name}
			sm.devices[fresh.ID] = fresh
			sm.deviceIPs[ip.String()] = struct{}{}
			sm.indexDeviceByIP(fresh)
		}
		sm.releaseUnpublishedSysName("LYO01-SWA01", ip)
		if _, held := sm.sysNamesInUse["LYO01-SWA01"]; held != published {
			t.Errorf("published=%v: name held after the batch = %v", published, held)
		}
	}
}

func TestClaimSysNameFreeAndHeld(t *testing.T) {
	sm := newCreateGateManager()
	ip := net.IPv4(10, 42, 5, 1).To4()
	if err := sm.claimSysName("edge-1", ip); err != nil {
		t.Fatalf("free name: %v", err)
	}
	if _, held := sm.sysNamesInUse["edge-1"]; !held {
		t.Fatal("a claimed name is not reserved")
	}
	// A held name with no live holder (reserved but not yet published) still
	// refuses, without an address to name.
	err := sm.claimSysName("edge-1", net.IPv4(10, 42, 5, 2).To4())
	var conflict *sysNameConflictError
	if !errors.As(err, &conflict) || err.Error() != `sys_name "edge-1" is held by another device` {
		t.Fatalf("held name: err = %v", err)
	}
	msg, status := createDevicesErrorResponse(err)
	if status != http.StatusConflict || msg != err.Error() {
		t.Errorf("createDevicesErrorResponse = %q, %d, want the message and 409", msg, status)
	}
	sm.releaseUnpublishedSysName("edge-1", ip)
	if _, held := sm.sysNamesInUse["edge-1"]; held {
		t.Error("the release kept a name no device published")
	}
}

// The seed carries the caller's identity to the device; without one the
// device draws its location as before and leaves the name to reserveSysName.
func TestSeedIdentity(t *testing.T) {
	sm := newCreateGateManager()
	name, loc := sm.seedIdentity(&ExportSeed{SysName: "LYO01-SWA01", Location: &WorldCity{Name: "Lyon", NoCoordinates: true}})
	if name != "LYO01-SWA01" || loc.Name != "Lyon" || !loc.NoCoordinates {
		t.Errorf("given identity: %q %+v", name, loc)
	}
	if _, held := sm.sysNamesInUse["LYO01-SWA01"]; !held {
		t.Error("the given name is not reserved at the device")
	}
	name, loc = sm.seedIdentity(nil)
	if name != "" || loc.Name == "" {
		t.Errorf("no seed: name %q (want empty), location %+v (want a drawn one)", name, loc)
	}
	name, loc = sm.seedIdentity(&ExportSeed{})
	if name != "" || loc.Name == "" {
		t.Errorf("seed without identity: name %q, location %+v", name, loc)
	}
}

// GET reports the name and the caller's location; a location given without
// coordinates reports none.
func TestListDevicesReportsIdentity(t *testing.T) {
	sm := newCreateGateManager()
	mk := func(id string, last byte, name string, loc WorldCity) {
		d := &DeviceSimulator{ID: id, IP: net.IPv4(10, 42, 0, last).To4(), sysName: name}
		d.cachedSysName.Store(name)
		d.cachedLocation.Store(loc)
		sm.devices[id] = d
	}
	mk("given", 1, "LYO01-SWA01", WorldCity{Name: "Lyon", NoCoordinates: true})
	mk("withcoords", 2, "LYO01-SWA02", WorldCity{Name: "Lyon", Latitude: 45.764, Longitude: 4.8357})
	byIP := map[string]DeviceInfo{}
	for _, d := range sm.ListDevices() {
		byIP[d.IP] = d
	}
	g := byIP["10.42.0.1"]
	if g.SysName != "LYO01-SWA01" || g.Location != "Lyon" || g.Latitude != nil || g.Longitude != nil {
		t.Errorf("given without coordinates: %+v", g)
	}
	w := byIP["10.42.0.2"]
	if w.SysName != "LYO01-SWA02" || w.Latitude == nil || *w.Latitude != 45.764 || w.Longitude == nil || *w.Longitude != 4.8357 {
		t.Errorf("given with coordinates: %+v", w)
	}
	raw, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"sys_name":"LYO01-SWA01"`) {
		t.Errorf("GET body lacks sys_name: %s", raw)
	}
}

// A GET entry posts back unchanged: the four fields GET reports are fields
// POST accepts under DisallowUnknownFields.
func TestIdentityRoundTripsThroughCreateRequest(t *testing.T) {
	lat, lng := 45.764, 4.8357
	info := DeviceInfo{IP: "10.42.0.1", SysName: "LYO01-SWA01", Location: "Lyon", Latitude: &lat, Longitude: &lng}
	raw, err := json.Marshal(struct {
		SysName   string   `json:"sys_name"`
		Location  string   `json:"location"`
		Latitude  *float64 `json:"latitude"`
		Longitude *float64 `json:"longitude"`
	}{info.SysName, info.Location, info.Latitude, info.Longitude})
	if err != nil {
		t.Fatal(err)
	}
	var req CreateDevicesRequest
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		t.Fatalf("POST refuses GET's identity fields: %v", err)
	}
	if req.SysName != info.SysName || req.Location != info.Location || *req.Latitude != lat || *req.Longitude != lng {
		t.Errorf("round trip lost a field: %+v", req)
	}
}

// Both creation paths take the caller's identity through seedIdentity, and
// claimSysName is called once, by the batch. The paths need root, so this is
// pinned by source, like TestSysNameReservationWiring.
func TestSeedIdentityWiring(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "device.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string][]string{}
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				switch name := callName(call); name {
				case "seedIdentity", "claimSysName", "releaseUnpublishedSysName", "getRandomLocation":
					calls[name] = append(calls[name], fd.Name.Name)
				}
			}
			return true
		})
	}
	if got := calls["seedIdentity"]; len(got) != 2 {
		t.Errorf("seedIdentity called from %v, want the two creation paths", got)
	}
	if got := calls["getRandomLocation"]; len(got) != 0 {
		t.Errorf("device.go draws a location directly in %v; draw through seedIdentity", got)
	}
	if got := calls["claimSysName"]; len(got) != 1 || got[0] != "createDevicesWithOptionsLocked" {
		t.Errorf("claimSysName called from %v, want once from createDevicesWithOptionsLocked", got)
	}
	if got := calls["releaseUnpublishedSysName"]; len(got) != 1 || got[0] != "createDevicesWithOptionsLocked" {
		t.Errorf("releaseUnpublishedSysName called from %v, want once from createDevicesWithOptionsLocked", got)
	}
}

// Two caller names that differ only in what a DNS label cannot carry land on
// one label. The zone keeps the bare label for the lower IP and gives the
// other a suffix from its address, so both stay resolvable.
func TestBuildZoneView_CallerNamesCollideOnOneLabel(t *testing.T) {
	v := buildZoneView([]deviceDNS{
		dev("10.42.5.2", "lyo01_swa01"),
		dev("10.42.5.1", "LYO01-SWA01"),
	}, "nl6.local", []string{"42.10.in-addr.arpa"})
	if v.NamesDisambiguated != 1 {
		t.Fatalf("disambiguated = %d, want 1", v.NamesDisambiguated)
	}
	if ip, _ := findA(v.Forward, "lyo01-swa01.nl6.local."); ip != "10.42.5.1" {
		t.Errorf("bare label -> %q, want 10.42.5.1", ip)
	}
	if ip, _ := findA(v.Forward, "lyo01-swa01-5-2.nl6.local."); ip != "10.42.5.2" {
		t.Errorf("suffixed label -> %q, want 10.42.5.2", ip)
	}
}

// The load check sizes every syslog entry with the costliest name the API
// accepts: 255 quotes, each doubled inside an SD-PARAM value. The largest entry
// it admits, with {{.SysName}} in both the HOSTNAME and an SD-PARAM value,
// still fits with that name, so no accepted name overflows an entry at fire
// time.
func TestSyslogCatalogSizedForTheLongestSysName(t *testing.T) {
	load := func(pad int) (*SyslogCatalog, error) {
		body := `{"entries":[{"name":"x","facility":"user","severity":"info","appName":"a","structuredData":{"host":"{{.SysName}}"},"template":"` + strings.Repeat("A", pad) + `"}]}`
		return parseSyslogCatalog([]byte(body), "<test>")
	}
	lo, hi := 0, maxSyslogMessageBytes
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if _, err := load(mid); err == nil {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	cat, err := load(lo)
	if err != nil {
		t.Fatalf("pad %d: %v", lo, err)
	}
	for _, name := range []string{strings.Repeat("H", maxDisplayStringOctets), strings.Repeat(`"`, maxDisplayStringOctets), strings.Repeat(`\`, maxDisplayStringOctets), strings.Repeat("]", maxDisplayStringOctets)} {
		if n := renderedSyslogSize(t, cat.Entries[0], name); n > maxSyslogMessageBytes {
			t.Errorf("the largest admitted entry renders to %d octets with a 255-octet sysName of %q, over %d", n, name[:1], maxSyslogMessageBytes)
		}
	}
}

// renderedSyslogSize encodes e as RFC 5424 with the load check's worst-case
// context and the given sysName as HOSTNAME, the way the exporter falls back
// to it, and returns the size the encoder produced or would have produced.
func renderedSyslogSize(t *testing.T, e *SyslogCatalogEntry, sysName string) int {
	t.Helper()
	ctx := syslogWorstCaseCtx()
	ctx.SysName = sysName
	resolved, err := e.resolveAgainst(ctx, nil)
	if err != nil {
		t.Fatalf("resolve %q: %v", e.Name, err)
	}
	if resolved.Hostname == "" {
		resolved.Hostname = sysName
	}
	var buf bytes.Buffer
	if err := (&RFC5424Encoder{}).Encode(&buf, resolved, time.Unix(ctx.Now, 0).UTC()); err != nil {
		return maxSyslogMessageBytes + 1
	}
	return buf.Len()
}

// Every shipped syslog catalog fits with the costliest name the API accepts.
func TestShippedSyslogCatalogsFitTheLongestSysName(t *testing.T) {
	universal, err := LoadEmbeddedSyslogCatalog()
	if err != nil {
		t.Fatal(err)
	}
	perType, err := ScanPerTypeSyslogCatalogs(universal, "resources")
	if err != nil {
		t.Fatal(err)
	}
	cats := map[string]*SyslogCatalog{"_universal": universal}
	for k, v := range perType {
		cats[k] = v
	}
	if len(cats) < 2 {
		t.Fatalf("found %d catalogs, want the universal one and the per-type overlays", len(cats))
	}
	name := strings.Repeat(`"`, maxDisplayStringOctets)
	for src, c := range cats {
		for _, e := range c.Entries {
			if n := renderedSyslogSize(t, e, name); n > maxSyslogMessageBytes {
				t.Errorf("%s entry %q renders to %d octets with a 255-octet sysName", src, e.Name, n)
			}
		}
	}
}

// The trap load check sizes {{.SysName}} at the longest name the API accepts:
// an entry that fits with the 42-octet name it used to assume, and overflows
// with a 255-octet one, is disabled.
func TestTrapCatalogSizedForTheLongestSysName(t *testing.T) {
	body := func(pad int) string {
		return `{"traps":[{"name":"x","snmpTrapOID":"1.3.6.1.4.1.99999.0.1","varbinds":[{"oid":"1.3.6.1.4.1.99999.1.1","type":"octet-string","value":"{{.SysName}}` + strings.Repeat("A", pad) + `"}]}]}`
	}
	fitsWith := func(c *Catalog, sysName string) bool {
		vbs, err := c.Entries[0].Resolve(TemplateCtx{SysName: sysName}, nil)
		if err != nil {
			t.Fatal(err)
		}
		n, err := v2cDryRenderSizer()(c.Entries[0], vbs, 4294967295)
		return err == nil && n <= maxTrapPDU
	}
	for pad := maxTrapPDU; pad > 0; pad-- {
		c, err := parseCatalog([]byte(body(pad)), "<test>")
		if err != nil {
			t.Fatalf("pad %d: %v", pad, err)
		}
		if !fitsWith(c, strings.Repeat("H", 42)) {
			continue
		}
		if fitsWith(c, strings.Repeat("H", maxDisplayStringOctets)) {
			t.Fatalf("pad %d fits both names; the probe proves nothing", pad)
		}
		if d := c.ApplySizeBudget(maxTrapPDU, "<test>"); len(d) != 1 {
			t.Fatalf("pad %d: an entry that overflows with a 255-octet sysName was not disabled", pad)
		}
		return
	}
	t.Fatal("no pad fits")
}

// A request whose only non-default field is sys_name or location must keep its
// seed, or the device would draw both at random.
func TestSeedCarriesIdentity(t *testing.T) {
	clean := ExportSeed{IfErrorScenario: IfErrorClean, IfFlapScenario: IfFlapClean, OpticalScenario: OpticalClean}
	if !seedCarriesNothing(&clean) {
		t.Fatal("an all-default seed should be dropped")
	}
	named := clean
	named.SysName = "LYO01-SWA01"
	if seedCarriesNothing(&named) {
		t.Error("a seed carrying only sys_name was dropped")
	}
	located := clean
	located.Location = &WorldCity{Name: "Lyon", NoCoordinates: true}
	if seedCarriesNothing(&located) {
		t.Error("a seed carrying only location was dropped")
	}
}
