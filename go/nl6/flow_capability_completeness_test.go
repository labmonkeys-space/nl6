/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// TestFlowCapabilityCompleteness enforces the flow-capability doctrine
// mechanically (#364): every device type shipped in resources/ must be in
// flowProfileMap XOR flowIncapableTypes.
//
// Why this is a TEST and not a load-time check: device types are not
// repo-static at runtime — operators can drop custom <type>.json files into
// the installed resources directory, and for those the compiled-in maps are
// unreachable, so a runtime XOR check would reject every custom type and
// delete that capability. The invariant is only enforceable where both maps
// are editable: the repo. So it lives in CI, and fails the PR that adds a
// device type without deciding its flow story — the silent alternative being
// edge-router flow ground truth for a type that may export no flow at all
// (the false pass the capability doctrine exists to prevent).
func TestFlowCapabilityCompleteness(t *testing.T) {
	entries, err := os.ReadDir("resources")
	if err != nil {
		t.Fatalf("read resources dir: %v", err)
	}
	types := 0
	for _, e := range entries {
		// Device types are directories; _common is shared catalog data, and
		// top-level files (limitations docs) are not types.
		if !e.IsDir() || strings.HasPrefix(e.Name(), "_") {
			continue
		}
		types++
		rf := e.Name() + ".json"
		_, mapped := flowProfileMap[rf]
		incapable := !SupportsFlowExport(rf)
		switch {
		case mapped && incapable:
			t.Errorf("%s is in BOTH flowProfileMap and flowIncapableTypes; pick one — "+
				"a capability cannot be simultaneously profiled and absent", rf)
		case !mapped && !incapable:
			t.Errorf("%s is in NEITHER flowProfileMap nor flowIncapableTypes. Decide its "+
				"flow story: add a realistic profile to flowProfileMap, or list it in "+
				"flowIncapableTypes if the real platform exports no flow records. Without "+
				"this it silently inherits edge-router flow ground truth (#364)", rf)
		case incapable && flowIncapableTypes[rf] == "":
			t.Errorf("%s: flowIncapableTypes row has no reason; the 400 that refuses "+
				"its flow block would state none", rf)
		}
	}
	if types == 0 {
		t.Fatal("enumerated zero device types; the resources layout changed and this test is checking nothing")
	}
}

// TestCreateDevicesHandler_FlowRejectionGivesTypeReason pins that the 400 for
// a flow block on a flow-incapable type states that type's own reason. One
// fixed sentence once called a software router a layer-1 transport platform.
func TestCreateDevicesHandler_FlowRejectionGivesTypeReason(t *testing.T) {
	tests := []struct {
		resourceFile string
		want         string
		wantAbsent   string
	}{
		{"ciena_waveserver5.json", "layer-1", ""},
		{"6wind_vrouter.json", "models only its NETCONF and YANG-Push surface", "layer-1"},
	}
	for _, tc := range tests {
		t.Run(tc.resourceFile, func(t *testing.T) {
			req := CreateDevicesRequest{
				StartIP: "10.0.0.1", DeviceCount: 1, Netmask: "24",
				ResourceFile: tc.resourceFile,
				Flow:         &DeviceFlowConfig{Collector: "127.0.0.1:2055", Protocol: "ipfix"},
			}
			body, _ := json.Marshal(req)
			r := httptest.NewRequest(http.MethodPost, "/api/v1/devices", bytes.NewReader(body))
			w := httptest.NewRecorder()
			createDevicesHandler(w, r)
			var resp APIResponse
			_ = json.Unmarshal(w.Body.Bytes(), &resp)
			if w.Code != http.StatusBadRequest || !strings.Contains(resp.Message, "does not support flow export") {
				t.Fatalf("want a 400 flow rejection, got %d %q", w.Code, resp.Message)
			}
			if !strings.Contains(resp.Message, tc.want) {
				t.Errorf("message %q lacks the type's reason %q", resp.Message, tc.want)
			}
			if tc.wantAbsent != "" && strings.Contains(resp.Message, tc.wantAbsent) {
				t.Errorf("message %q states %q, which is false for this type", resp.Message, tc.wantAbsent)
			}
		})
	}
}
