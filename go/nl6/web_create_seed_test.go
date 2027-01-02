/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"reflect"
	"testing"
)

// createSeedOf posts body to the create handler and returns the seed the batch
// received. The batch stops at its privilege check, after the probe.
func createSeedOf(t *testing.T, body string) *ExportSeed {
	t.Helper()
	var seed *ExportSeed
	called := false
	prev := createBatchSeedProbe
	createBatchSeedProbe = func(s *ExportSeed) { seed, called = s, true }
	t.Cleanup(func() { createBatchSeedProbe = prev })

	w := postCreateDevices(t, newCreateGateRESTManager(t), body)
	if !called {
		t.Fatalf("the request never reached the batch: status %d, body %s", w.Code, w.Body.String())
	}
	return seed
}

// A field the request sets alone must reach the batch. The handler once
// dropped a seed it judged empty by a list of fields, and the list left the
// write-admission policy out: write_community alone created read-only devices,
// and set_min_security_level "priv" alone admitted authNoPriv writes.
func TestCreateHandlerPassesAFieldSentAloneToTheBatch(t *testing.T) {
	admission := func(community string, v3 *SNMPv3Config) setAdmissionConfig {
		adm, err := newSetAdmission(community, v3)
		if err != nil {
			t.Fatalf("newSetAdmission: %v", err)
		}
		return adm
	}
	rows := []struct {
		name     string
		resource string // empty means gategood.json
		fields   string
		set      func(want *ExportSeed) // what the field changes on a clean seed
	}{
		{"nothing", "", ``, func(*ExportSeed) {}},
		{"write_community", "", `,"write_community":"writeme"`,
			func(want *ExportSeed) { want.SetAdmission = admission("writeme", nil) }},
		{"set_min_security_level priv", "", `,"snmpv3":{"set_min_security_level":"priv"}`,
			func(want *ExportSeed) {
				want.SetAdmission = admission("", &SNMPv3Config{SetMinSecurityLevel: "priv"})
			}},
		{"set_min_security_level none", "", `,"snmpv3":{"set_min_security_level":"none"}`,
			func(want *ExportSeed) {
				want.SetAdmission = admission("", &SNMPv3Config{SetMinSecurityLevel: "none"})
			}},
		{"if_flap_scenario", "", `,"if_flap_scenario":"rare"`,
			func(want *ExportSeed) { want.IfFlapScenario = IfFlapRare }},
		{"if_error_scenario", "", `,"if_error_scenario":"degraded"`,
			func(want *ExportSeed) { want.IfErrorScenario = IfErrorDegraded }},
		{"if_load_scenario", "", `,"if_load_scenario":"Busy"`,
			func(want *ExportSeed) { want.IfLoadScenario = IfLoadBusy }},
		// Only an optical type accepts a band other than clean.
		{"optical_scenario", "ciena_waveserver5.json", `,"optical_scenario":"failing"`,
			func(want *ExportSeed) { want.OpticalScenario = OpticalFailing }},
		{"sys_name", "", `,"sys_name":"LYO01-SWA01"`,
			func(want *ExportSeed) { want.SysName = "LYO01-SWA01" }},
		{"location", "", `,"location":"Lyon"`,
			func(want *ExportSeed) { want.Location = &WorldCity{Name: "Lyon", NoCoordinates: true} }},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			resource := r.resource
			if resource == "" {
				resource = "gategood.json"
			}
			clean := ExportSeed{IfErrorScenario: IfErrorClean, IfFlapScenario: IfFlapClean, IfLoadScenario: IfLoadSaturated, OpticalScenario: OpticalClean}
			want := clean
			r.set(&want)

			got := createSeedOf(t, `{"start_ip":"10.42.5.1","device_count":1,"resource_file":"`+resource+`"`+r.fields+`}`)
			// No seed creates the device a clean seed creates.
			if got == nil {
				got = &clean
			}
			if !reflect.DeepEqual(*got, want) {
				t.Errorf("seed = %+v, want %+v", *got, want)
			}
		})
	}
}
