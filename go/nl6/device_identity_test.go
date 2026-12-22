/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"reflect"
	"slices"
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
		{name: "the other coordinate bounds", req: CreateDevicesRequest{DeviceCount: 1, Location: "pole", Latitude: f64(90), Longitude: f64(-180)}},
		{name: "name with the last printable byte", req: CreateDevicesRequest{DeviceCount: 1, SysName: "a~b"}},
		{name: "location with a no-break space", req: CreateDevicesRequest{DeviceCount: 1, Location: "a b"}},
		{name: "name with DEL", req: CreateDevicesRequest{DeviceCount: 1, SysName: "a\x7fb"},
			want: `sys_name must be printable ASCII (0x20 to 0x7E): byte 0x7f at offset 1`},
		{name: "location with the last C1 control", req: CreateDevicesRequest{DeviceCount: 1, Location: "a\u009fb"},
			want: `location must hold no control character: U+009F at offset 1`},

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
		name, _ := sm.reserveDeviceIdentity(&ExportSeed{SysName: "LYO01-SWA01"}, "x", ip)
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

// reserveDeviceIdentity gives a device the caller's name and location, drawing
// what the seed does not carry, and reserves the name it returns either way.
func TestReserveDeviceIdentity(t *testing.T) {
	orig := randomDeviceName
	t.Cleanup(func() { randomDeviceName = orig })
	randomDeviceName = func(_ *rand.Rand, typeSlug string) string { return "drawn-" + typeSlug }
	ip := net.IPv4(10, 42, 5, 1).To4()
	lyon := &WorldCity{Name: "Lyon", NoCoordinates: true}
	for _, tc := range []struct {
		name     string
		seed     *ExportSeed
		wantName string
		wantLoc  *WorldCity // nil: drawn
	}{
		{"no seed", nil, "drawn-x", nil},
		{"seed without identity", &ExportSeed{}, "drawn-x", nil},
		{"name only", &ExportSeed{SysName: "LYO01-SWA01"}, "LYO01-SWA01", nil},
		{"location only", &ExportSeed{Location: lyon}, "drawn-x", lyon},
		{"name and location", &ExportSeed{SysName: "LYO01-SWA01", Location: lyon}, "LYO01-SWA01", lyon},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sm := newCreateGateManager()
			name, loc := sm.reserveDeviceIdentity(tc.seed, "x", ip)
			if name != tc.wantName {
				t.Errorf("name = %q, want %q", name, tc.wantName)
			}
			if _, held := sm.sysNamesInUse[name]; !held || len(sm.sysNamesInUse) != 1 {
				t.Errorf("reserved %v, want exactly %q", sm.sysNamesInUse, name)
			}
			switch {
			case tc.wantLoc != nil && loc != *tc.wantLoc:
				t.Errorf("location = %+v, want %+v", loc, *tc.wantLoc)
			case tc.wantLoc == nil && loc.Name == "":
				t.Errorf("location = %+v, want a drawn one", loc)
			}
		})
	}
}

// The handler refuses an identity for more than one device. The batch refuses
// it too, for any other caller, before claiming the name, and the refusal is
// caller data, so it answers 400 rather than 500.
func TestBatchRefusesAnIdentityForSeveralDevices(t *testing.T) {
	sm := newCreateGateRESTManager(t)
	_, err := sm.CreateDevicesWithOptions("10.42.5.1", 2, "16", "gategood.json", nil, false, 0, false, "", 161, &ExportSeed{SysName: "LYO01-SWA01"})
	msg, status := createDevicesErrorResponse(err)
	if want := "sys_name and location describe one device, but the batch creates 2"; status != http.StatusBadRequest || msg != want {
		t.Errorf("err = %v answers %d %q, want 400 %q", err, status, msg, want)
	}
	if _, held := sm.sysNamesInUse["LYO01-SWA01"]; held {
		t.Error("the refused batch claimed the name")
	}
}

// A request that gives a location and no name claims no name. At an address a
// running device holds, as at a free one, the batch goes past the claim to the
// privilege check: an empty name claimed there would be a 409 for a request
// that names nothing.
func TestLocationOnlyRequestClaimsNoName(t *testing.T) {
	for _, occupied := range []bool{false, true} {
		t.Run(fmt.Sprintf("occupied=%v", occupied), func(t *testing.T) {
			sm := newCreateGateRESTManager(t)
			if occupied {
				holder := &DeviceSimulator{ID: "h", IP: net.IPv4(10, 42, 5, 1).To4(), sysName: "LYO01-SWA01"}
				sm.devices[holder.ID] = holder
				sm.deviceIPs[holder.IP.String()] = struct{}{}
				sm.indexDeviceByIP(holder)
				sm.sysNamesInUse = map[string]struct{}{"LYO01-SWA01": {}}
			}
			w := postCreateDevices(t, sm, `{"start_ip":"10.42.5.1","device_count":1,"resource_file":"gategood.json","location":"Lyon"}`)
			if !strings.Contains(w.Body.String(), "root privileges required") {
				t.Fatalf("status %d: the batch did not reach the privilege check: %s", w.Code, w.Body.String())
			}
			if _, held := sm.sysNamesInUse[""]; held {
				t.Error("the batch reserved an empty name")
			}
		})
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

// Both creation paths take their identity through reserveDeviceIdentity, and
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
				case "reserveDeviceIdentity", "reserveBatchIdentities", "claimSysName", "releaseUnpublishedSysName", "getRandomLocation":
					calls[name] = append(calls[name], fd.Name.Name)
				}
			}
			return true
		})
	}
	if got := calls["reserveDeviceIdentity"]; len(got) != 0 {
		t.Errorf("device.go reserves one identity at a time in %v; reserve the batch through reserveBatchIdentities", got)
	}
	if got := calls["reserveBatchIdentities"]; !slices.Equal(got, []string{"createDevicesWithOptionsLocked", "createDevicesParallel"}) {
		t.Errorf("reserveBatchIdentities called from %v, want once from each creation path", got)
	}
	if got := calls["getRandomLocation"]; len(got) != 0 {
		t.Errorf("device.go draws a location directly in %v; draw through reserveDeviceIdentity", got)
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

// largestAdmittedSyslogEntry returns the largest entry the load check admits
// with {{.SysName}} in an SD-PARAM value and, through the fallback, in the
// HOSTNAME: the entry a long name costs the most.
func largestAdmittedSyslogEntry(t *testing.T) *SyslogCatalogEntry {
	t.Helper()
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
	return cat.Entries[0]
}

// The load check sizes {{.SysName}} at the 64 octets it assumed before a
// caller could choose the name, so a catalog that loaded then still loads.
// The largest entry it admits fits that name and not a 255-octet name of
// quotes: a device given such a name fails that entry at fire time, which
// counts it in send_failures. Shipped catalogs fit the longest name
// (TestShippedSyslogCatalogsFitTheLongestSysName).
func TestSyslogLoadCheckKeepsItsSysNameSize(t *testing.T) {
	e := largestAdmittedSyslogEntry(t)
	if n := renderedSyslogSize(t, e, strings.Repeat("H", 64)); n > maxSyslogMessageBytes {
		t.Errorf("the largest admitted entry renders to %d octets with a 64-octet sysName, over %d", n, maxSyslogMessageBytes)
	}
	if n := renderedSyslogSize(t, e, strings.Repeat(`"`, maxDisplayStringOctets)); n <= maxSyslogMessageBytes {
		t.Errorf("the largest admitted entry fits a 255-octet sysName of quotes (%d octets): the load check sizes the long name, so a catalog that loaded before can be refused", n)
	}
}

// renderedSyslogSize encodes e as RFC 5424 with the load check's worst-case
// context and the given sysName as HOSTNAME, the way the exporter falls back
// to it, and returns the size the encoder produced, or one octet over the bound
// when the encoder refused it.
func renderedSyslogSize(t *testing.T, e *SyslogCatalogEntry, sysName string) int {
	t.Helper()
	return renderedSyslogSizeWith(t, &RFC5424Encoder{}, e, sysName)
}

// renderedSyslogSizeWith is renderedSyslogSize with the given encoder.
func renderedSyslogSizeWith(t *testing.T, enc SyslogEncoder, e *SyslogCatalogEntry, sysName string) int {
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
	if err := enc.Encode(&buf, resolved, time.Unix(ctx.Now, 0).UTC()); err != nil {
		return maxSyslogMessageBytes + 1
	}
	return buf.Len()
}

// Every shipped syslog catalog fits with the costliest name the API accepts, in
// both formats a fleet can send.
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
	for _, enc := range []struct {
		format string
		enc    SyslogEncoder
	}{{"RFC 5424", &RFC5424Encoder{}}, {"RFC 3164", &RFC3164Encoder{}}} {
		for src, c := range cats {
			for _, e := range c.Entries {
				if n := renderedSyslogSizeWith(t, enc.enc, e, name); n > maxSyslogMessageBytes {
					t.Errorf("%s entry %q renders to %d octets as %s with a 255-octet sysName", src, e.Name, n, enc.format)
				}
			}
		}
	}
}

// The trap load check sizes {{.SysName}} at the 42 octets it assumed before a
// caller could choose the name: an entry that fits that name and overflows with
// a 255-octet one stays enabled, and a device given the long name fails it at
// fire time, which counts it in send_failures.
func TestTrapLoadCheckKeepsItsSysNameSize(t *testing.T) {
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
		if d := c.ApplySizeBudget(maxTrapPDU, "<test>"); len(d) != 0 {
			t.Fatalf("pad %d: an entry that fits the 42-octet name was disabled: %v", pad, d)
		}
		return
	}
	t.Fatal("no pad fits")
}

// No shipped trap entry grows with the name, so the load check, which sizes the
// name assumed before a caller could choose one, covers every shipped entry for
// any name a caller gives. The name reaches a trap only through the varbinds,
// so equal varbinds mean equal traps whatever the SNMP version of the fleet.
func TestShippedTrapCatalogsDoNotGrowWithTheSysName(t *testing.T) {
	universal, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatal(err)
	}
	perType, err := ScanPerTypeTrapCatalogs(universal, "resources")
	if err != nil {
		t.Fatal(err)
	}
	cats := map[string]*Catalog{"_universal": universal}
	for k, v := range perType {
		cats[k] = v
	}
	if len(cats) < 2 {
		t.Fatalf("found %d catalogs, want the universal one and the per-type overlays", len(cats))
	}
	resolve := func(e *CatalogEntry, sysName string) []Varbind {
		ctx := trapWorstCaseCtx()
		ctx.SysName = sysName
		vbs, err := e.Resolve(ctx, nil)
		if err != nil {
			t.Fatalf("resolve %q: %v", e.Name, err)
		}
		return vbs
	}
	for src, c := range cats {
		for _, e := range c.Entries {
			short, long := resolve(e, trapWorstCaseCtx().SysName), resolve(e, strings.Repeat("H", maxDisplayStringOctets))
			if !reflect.DeepEqual(short, long) {
				t.Errorf("%s entry %q carries the sysName in its varbinds:\n%v\nbecomes\n%v", src, e.Name, short, long)
			}
		}
	}
}

// A device whose name makes an entry overflow fails it at every fire. Each
// failure counts in send_failures, and the first one only is logged, as on the
// trap exporter: a fleet of such devices would otherwise log at fire cadence
// times the number of devices. The scheduler fires background and scenario
// messages through fireWithRecover, which logs the errors no one else does, so
// the test fires through it as well as on demand.
func TestSyslogEncodeFailureIsLoggedOncePerExporter(t *testing.T) {
	e := largestAdmittedSyslogEntry(t)
	exp := NewSyslogExporter(SyslogExporterOptions{
		DeviceIP:     net.IPv4(10, 42, 0, 9).To4(),
		Encoder:      &RFC5424Encoder{},
		Collector:    &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 514},
		CollectorStr: "127.0.0.1:514",
		Format:       SyslogFormat5424,
		SysName:      strings.Repeat(`"`, maxDisplayStringOctets),
	})
	exp.writeOverride = func([]byte) error {
		t.Error("an overflowing entry reached the wire")
		return nil
	}
	var logged bytes.Buffer
	prev, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(prevFlags) })

	const fires = 3
	for i := 0; i < fires; i++ {
		if err := exp.Fire(e, nil); err == nil {
			t.Fatalf("fire %d: an entry over %d octets encoded", i, maxSyslogMessageBytes)
		}
	}
	sched := &SyslogScheduler{}
	for i := 0; i < fires; i++ {
		sched.fireWithRecover(backgroundSyslogFirer{exp}, exp.deviceIP, e)
	}
	if got := exp.Stats().SendFailures.Load(); got != 2*fires {
		t.Errorf("send_failures = %d, want %d", got, 2*fires)
	}
	var lines int
	for _, l := range strings.Split(logged.String(), "\n") {
		if strings.Contains(l, "10.42.0.9") {
			lines++
		}
	}
	if lines != 1 {
		t.Errorf("logged %d lines for the device, want 1:\n%s", lines, logged.String())
	}
}

// requestIdentity is the step from a create request to its seed: the name as
// given, and a location with the coordinates given, or marked as having none.
func TestRequestIdentity(t *testing.T) {
	lat, lng := 45.764, 4.8357
	for _, tc := range []struct {
		name string
		req  CreateDevicesRequest
		want *WorldCity
	}{
		{"nothing", CreateDevicesRequest{}, nil},
		{"name only", CreateDevicesRequest{SysName: "LYO01-SWA01"}, nil},
		{"location only", CreateDevicesRequest{Location: "Lyon"}, &WorldCity{Name: "Lyon", NoCoordinates: true}},
		{"location with coordinates", CreateDevicesRequest{SysName: "LYO01-SWA01", Location: "Lyon", Latitude: &lat, Longitude: &lng},
			&WorldCity{Name: "Lyon", Latitude: lat, Longitude: lng}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, loc := requestIdentity(&tc.req)
			if name != tc.req.SysName {
				t.Errorf("name = %q, want %q", name, tc.req.SysName)
			}
			switch {
			case tc.want == nil && loc != nil:
				t.Errorf("location = %+v, want none", *loc)
			case tc.want != nil && loc == nil:
				t.Errorf("location = none, want %+v", *tc.want)
			case tc.want != nil && *loc != *tc.want:
				t.Errorf("location = %+v, want %+v", *loc, *tc.want)
			}
		})
	}
}

// The create handler puts requestIdentity's result on the seed, and nothing
// else in the handler writes either field. Past that point the batch needs
// root, so the wiring is pinned by source, like TestSeedIdentityWiring.
func TestRequestIdentityWiring(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "web.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found int
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "createDevicesHandler" {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != 2 || len(as.Rhs) != 1 {
				return true
			}
			call, ok := as.Rhs[0].(*ast.CallExpr)
			if !ok || callName(call) != "requestIdentity" {
				return true
			}
			for i, field := range []string{"SysName", "Location"} {
				sel, ok := as.Lhs[i].(*ast.SelectorExpr)
				var id *ast.Ident
				if ok {
					id, ok = sel.X.(*ast.Ident)
				}
				if !ok || id.Name != "seed" || sel.Sel.Name != field {
					t.Errorf("requestIdentity result %d is not assigned to seed.%s", i, field)
				}
			}
			found++
			return true
		})
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if len(n.Rhs) == 1 {
					if call, ok := n.Rhs[0].(*ast.CallExpr); ok && callName(call) == "requestIdentity" {
						return true
					}
				}
				for _, lhs := range n.Lhs {
					if field := seedIdentityField(lhs); field != "" {
						t.Errorf("createDevicesHandler writes seed.%s at %s outside the requestIdentity assignment", field, fset.Position(n.Pos()))
					}
				}
			case *ast.CompositeLit:
				if id, ok := n.Type.(*ast.Ident); ok && id.Name == "ExportSeed" {
					for _, elt := range n.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							if key, ok := kv.Key.(*ast.Ident); ok && (key.Name == "SysName" || key.Name == "Location") {
								t.Errorf("createDevicesHandler sets %s in an ExportSeed literal at %s", key.Name, fset.Position(kv.Pos()))
							}
						}
					}
				}
			}
			return true
		})
	}
	if found != 1 {
		t.Errorf("createDevicesHandler assigns requestIdentity's result %d times, want once, to seed.SysName and seed.Location", found)
	}
}

// seedIdentityField names the identity field an assignment target writes,
// seed.SysName or seed.Location or anything reached through them, or "".
func seedIdentityField(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && id.Name == "seed" && (x.Sel.Name == "SysName" || x.Sel.Name == "Location") {
				return x.Sel.Name
			}
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		default:
			return ""
		}
	}
}

// Both creation paths reserve the identities of the whole batch with one
// reserveBatchIdentities call before they create a device, and release the name
// of every device that fails. A path that reserved per device would let a
// failure, or in the parallel path goroutine timing, decide which of two
// colliding devices keeps the plain name, and the names would differ from one
// start to the next. The paths need root, so this is pinned by source.
func TestBothPathsReserveTheBatchBeforeTheyCreateADevice(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "device.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, decl := range f.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok {
			funcs[fd.Name.Name] = fd
		}
	}
	// callsTo returns the calls under n to a function of one of the names.
	callsTo := func(n ast.Node, names ...string) []*ast.CallExpr {
		var found []*ast.CallExpr
		ast.Inspect(n, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && slices.Contains(names, callName(call)) {
				found = append(found, call)
			}
			return true
		})
		return found
	}
	// firstRepeat returns the position of the first loop or goroutine of fd:
	// everything before it runs once per batch.
	firstRepeat := func(fd *ast.FuncDecl) token.Pos {
		first := fd.End()
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch n.(type) {
			case *ast.ForStmt, *ast.RangeStmt, *ast.GoStmt:
				if n.Pos() < first {
					first = n.Pos()
				}
			}
			return true
		})
		return first
	}

	for _, name := range []string{"createDevicesWithOptionsLocked", "createDevicesParallel"} {
		fd := funcs[name]
		reserves := callsTo(fd.Body, "reserveBatchIdentities")
		if len(reserves) != 1 {
			t.Fatalf("%s calls reserveBatchIdentities %d times, want once", name, len(reserves))
		}
		// The sequential path reserves inside its branch of the function, so
		// its bound is the device loop that follows the call.
		bound := firstRepeat(fd)
		if name == "createDevicesWithOptionsLocked" {
			bound = token.NoPos
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if loop, ok := n.(*ast.ForStmt); ok && bound == token.NoPos && len(callsTo(loop, "Start")) > 0 {
					bound = loop.Pos()
				}
				return true
			})
		}
		if bound == token.NoPos || reserves[0].Pos() > bound {
			t.Errorf("%s reserves the batch at %s, inside or after its device loop", name, fset.Position(reserves[0].Pos()))
		}
	}

	// The parallel worker releases in the branch where createSingleDevice
	// failed, and nowhere else.
	var worker *ast.GoStmt
	ast.Inspect(funcs["createDevicesParallel"].Body, func(n ast.Node) bool {
		if g, ok := n.(*ast.GoStmt); ok && worker == nil {
			worker = g
		}
		return true
	})
	if worker == nil {
		t.Fatal("createDevicesParallel starts no worker")
	}
	var failed *ast.IfStmt
	ast.Inspect(worker, func(n ast.Node) bool {
		if ifs, ok := n.(*ast.IfStmt); ok {
			if not, ok := ifs.Cond.(*ast.UnaryExpr); ok && not.Op == token.NOT {
				if call, ok := not.X.(*ast.CallExpr); ok && callName(call) == "createSingleDevice" {
					failed = ifs
				}
			}
		}
		return true
	})
	switch {
	case failed == nil:
		t.Error("the worker has no `if !sm.createSingleDevice(...)` branch")
	case len(callsTo(failed.Body, "releaseSysName")) != 1 || len(callsTo(worker, "releaseSysName")) != 1:
		t.Error("the worker must release the name once, in the branch where createSingleDevice failed")
	}
	if n := len(callsTo(funcs["createSingleDevice"].Body,
		"reserveBatchIdentities", "reserveDeviceIdentity", "reserveSysName", "releaseSysName", "releaseSysNameLocked")); n != 0 {
		t.Error("createSingleDevice reserves or releases a name; the batch reserves and the worker releases")
	}

	// The sequential loop releases on every exit that creates no device. The
	// one exit that keeps its hands off is the device already running.
	ast.Inspect(funcs["createDevicesWithOptionsLocked"].Body, func(n ast.Node) bool {
		ifs, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}
		skips := false
		for _, st := range ifs.Body.List {
			if br, ok := st.(*ast.BranchStmt); ok && br.Tok == token.CONTINUE {
				skips = true
			}
		}
		if sel, ok := ifs.Cond.(*ast.SelectorExpr); ok && sel.Sel.Name == "running" {
			return true
		}
		if skips && len(callsTo(ifs.Body, "releaseSysName")) != 1 {
			t.Errorf("%s: the sequential loop skips a device here without releasing its name", fset.Position(ifs.Pos()))
		}
		return true
	})
}
