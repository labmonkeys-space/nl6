/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// These tests swap the global manager and the journal, so none is parallel.

func snapshotDeviceWithState(t *testing.T, ip string, nIf int) *DeviceSimulator {
	t.Helper()
	speeds := make([]uint64, nIf)
	for i := range speeds {
		speeds[i] = 1_000_000_000
	}
	res := buildTestResources(t, speeds)
	mc := NewMetricsCycler(0, GetDeviceProfile(""), newBootClock(time.Now()))
	mc.InitIfCountersWithScenario(res, 1, IfErrorClean)
	return &DeviceSimulator{
		IP: net.ParseIP(ip), SNMPPort: 161, resourceFile: "cisco_ios.json",
		sysName: "sw-" + ip, running: true, resources: res, metricsCycler: mc,
	}
}

func getSnapshot(t *testing.T, mgr *SimulatorManager) (fleetSnapshot, string) {
	t.Helper()
	t.Cleanup(swapGlobalManager(mgr))
	rr := httptest.NewRecorder()
	setupRoutes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Success bool          `json:"success"`
		Data    fleetSnapshot `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %q: %v", rr.Body.String(), err)
	}
	if !resp.Success || !strings.HasPrefix(rr.Body.String(), `{"success":true,"message":"Success","data":{`) {
		t.Fatalf("body %s is not the success envelope", rr.Body.String())
	}
	return resp.Data, rr.Body.String()
}

// Without a manager the snapshot answers 503 in the JSON error envelope.
func TestFleetSnapshotNoManagerIsJSONError(t *testing.T) {
	t.Cleanup(swapGlobalManager(nil))
	rr := httptest.NewRecorder()
	setupRoutes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rr.Code)
	}
	var resp APIResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || resp.Success || resp.Message == "" {
		t.Fatalf("body %q is not a JSON error envelope (err %v)", rr.Body.String(), err)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
}

func TestFleetSnapshotEmptyFleet(t *testing.T) {
	_, body := getSnapshot(t, newTestManager())
	for _, want := range []string{`"devices":[]`, `"links":[]`} {
		if !strings.Contains(body, want) {
			t.Fatalf("body %s lacks %s", body, want)
		}
	}
}

func TestFleetSnapshotDeviceWithoutStateEngine(t *testing.T) {
	mgr := newTestManager()
	mgr.devices["a"] = &DeviceSimulator{IP: net.ParseIP("10.42.0.1"), SNMPPort: 161, resourceFile: "cisco_ios.json", running: true}
	_, body := getSnapshot(t, mgr)
	if !strings.Contains(body, `"interfaces":[]`) {
		t.Fatalf("body %s lacks empty interfaces", body)
	}
}

func TestFleetSnapshotOrdersByIP(t *testing.T) {
	mgr := newTestManager()
	for _, ip := range []string{"10.42.0.10", "10.42.0.9", "10.42.1.0"} {
		mgr.devices[ip] = &DeviceSimulator{IP: net.ParseIP(ip), SNMPPort: 161, running: true}
	}
	s, _ := getSnapshot(t, mgr)
	var got []string
	for _, d := range s.Devices {
		got = append(got, d.IP)
	}
	if want := []string{"10.42.0.9", "10.42.0.10", "10.42.1.0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestFleetSnapshotSkipsStoppedDevice(t *testing.T) {
	mgr := newTestManager()
	mgr.devices["up"] = &DeviceSimulator{IP: net.ParseIP("10.42.0.1"), SNMPPort: 161, running: true}
	mgr.devices["down"] = &DeviceSimulator{IP: net.ParseIP("10.42.0.2"), SNMPPort: 161}
	s, _ := getSnapshot(t, mgr)
	if len(s.Devices) != 1 || s.Devices[0].IP != "10.42.0.1" {
		t.Fatalf("devices = %+v, want only the running one", s.Devices)
	}
}

func TestFleetSnapshotInterfaceState(t *testing.T) {
	d := snapshotDeviceWithState(t, "10.42.0.1", 4)
	st := d.metricsCycler.ifCounters.Load().State()
	st.SetLinkState(3, OperDown)
	st.ApplyAdminStatus(4, AdminDown)
	mgr := newTestManager()
	mgr.devices["a"] = d
	s, _ := getSnapshot(t, mgr)
	ifs := s.Devices[0].Interfaces
	if len(ifs) != 4 {
		t.Fatalf("interfaces = %+v, want 4", ifs)
	}
	want := map[int][2]string{1: {"up", "up"}, 3: {"up", "down"}, 4: {"down", "down"}}
	for i, in := range ifs {
		if in.IfIndex != i+1 {
			t.Fatalf("interface %d has if_index %d", i, in.IfIndex)
		}
		if w, ok := want[in.IfIndex]; ok && (in.AdminStatus != w[0] || in.OperStatus != w[1]) {
			t.Errorf("if_index %d = admin %s oper %s, want %v", in.IfIndex, in.AdminStatus, in.OperStatus, w)
		}
	}
}

func TestFleetSnapshotIfNameMatchesJournal(t *testing.T) {
	d := snapshotDeviceWithState(t, "10.42.0.1", 4)
	cat, _ := LoadEmbeddedCatalog()
	mc := newMockCollector(t, false)
	defer mc.Close()
	e := newJournalTrapExporter(t, TrapModeTrap, mc)
	e.ifNameFn = deviceIfNameFn(d)
	j := startedJournal(t)
	e.FireForStateChange(cat.ByName["linkDown"], StateChange{IfIndex: 3, Admin: AdminUp, Oper: OperDown})
	row := onlyRow(t, j)
	if len(row.ID.Interfaces) != 1 {
		t.Fatalf("row interfaces = %+v", row.ID.Interfaces)
	}
	mgr := newTestManager()
	mgr.devices["a"] = d
	s, _ := getSnapshot(t, mgr)
	if got, want := s.Devices[0].Interfaces[2].IfName, row.ID.Interfaces[0].IfName; got != want || got == "" {
		t.Fatalf("snapshot if_name %q, journal if_name %q", got, want)
	}
}

func TestFleetSnapshotCarriesLinks(t *testing.T) {
	mgr := newTestManager()
	mgr.topology = NewTopology()
	link := LinkJSON{A: LinkEndpointJSON{IP: "10.42.0.1", IfIndex: 1}, B: LinkEndpointJSON{IP: "10.42.0.2", IfIndex: 2}}
	if err := mgr.topology.AddLinks([]LinkJSON{link}); err != nil {
		t.Fatal(err)
	}
	s, _ := getSnapshot(t, mgr)
	if !reflect.DeepEqual(s.Links, []LinkJSON{link}) {
		t.Fatalf("links = %+v, want %+v", s.Links, link)
	}
}

// The snapshot is read next to the journal and logged by test tooling, so its
// field set is exact. Adding a field means deciding it is safe to publish.
func TestFleetSnapshotFieldSetIsExact(t *testing.T) {
	keys := func(v any) []string {
		var out []string
		typ := reflect.TypeOf(v)
		for i := 0; i < typ.NumField(); i++ {
			out = append(out, strings.Split(typ.Field(i).Tag.Get("json"), ",")[0])
		}
		sort.Strings(out)
		return out
	}
	if got, want := keys(snapshotInterface{}), []string{"admin_status", "if_index", "if_name", "oper_status"}; !reflect.DeepEqual(got, want) {
		t.Errorf("snapshotInterface keys = %v, want %v", got, want)
	}
	if got, want := keys(snapshotDevice{}), []string{"device_type", "interfaces", "ip", "resource", "sys_location", "sys_name"}; !reflect.DeepEqual(got, want) {
		t.Errorf("snapshotDevice keys = %v, want %v", got, want)
	}
	if got, want := keys(fleetSnapshot{}), []string{"devices", "links", "taken_at"}; !reflect.DeepEqual(got, want) {
		t.Errorf("fleetSnapshot keys = %v, want %v", got, want)
	}
	if got, want := keys(LinkJSON{}), []string{"a", "b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("LinkJSON keys = %v, want %v", got, want)
	}
	if got, want := keys(LinkEndpointJSON{}), []string{"ifindex", "ip"}; !reflect.DeepEqual(got, want) {
		t.Errorf("LinkEndpointJSON keys = %v, want %v", got, want)
	}
}
