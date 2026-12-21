/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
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
	const prefix = `{"start_ip":"10.42.5.1","device_count":1,"resource_file":"gategood.json"`
	admission := func(community string, v3 *SNMPv3Config) setAdmissionConfig {
		adm, err := newSetAdmission(community, v3)
		if err != nil {
			t.Fatalf("newSetAdmission: %v", err)
		}
		return adm
	}
	rows := []struct {
		name          string
		fields        string
		wantAdmission setAdmissionConfig
		wantFlap      IfFlapScenario
	}{
		{"nothing", ``, setAdmissionConfig{}, IfFlapClean},
		{"write_community", `,"write_community":"writeme"`, admission("writeme", nil), IfFlapClean},
		{"set_min_security_level priv", `,"snmpv3":{"set_min_security_level":"priv"}`,
			admission("", &SNMPv3Config{SetMinSecurityLevel: "priv"}), IfFlapClean},
		{"set_min_security_level none", `,"snmpv3":{"set_min_security_level":"none"}`,
			admission("", &SNMPv3Config{SetMinSecurityLevel: "none"}), IfFlapClean},
		{"if_flap_scenario", `,"if_flap_scenario":"rare"`, setAdmissionConfig{}, IfFlapRare},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			seed := createSeedOf(t, prefix+r.fields+`}`)
			// setAdmissionOf is how both creation paths read the policy.
			if got := setAdmissionOf(seed); got != r.wantAdmission {
				t.Errorf("write admission = %+v, want %+v", got, r.wantAdmission)
			}
			// No seed creates a clean device, as a clean seed does.
			flap := IfFlapClean
			if seed != nil {
				flap = seed.IfFlapScenario
			}
			if flap != r.wantFlap {
				t.Errorf("if_flap_scenario = %q, want %q", flap, r.wantFlap)
			}
		})
	}
}
