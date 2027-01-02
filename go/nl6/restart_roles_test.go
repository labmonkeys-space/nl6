/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// universalCatalogLabel names the embedded catalog in the maps below, next to
// the device type slugs.
const universalCatalogLabel = "universal"

// mergedTrapCatalogs returns the universal trap catalog and every per-type
// catalog, merged as a device resolves it.
func mergedTrapCatalogs(t *testing.T) map[string]*Catalog {
	t.Helper()
	universal, err := LoadEmbeddedCatalog()
	if err != nil {
		t.Fatal(err)
	}
	perType, err := ScanPerTypeTrapCatalogs(universal, "resources")
	if err != nil {
		t.Fatal(err)
	}
	if len(perType) == 0 {
		t.Fatal("no per-type trap catalog found, so the overlays are not checked")
	}
	perType[universalCatalogLabel] = universal
	return perType
}

// mergedSyslogCatalogs is mergedTrapCatalogs for syslog.
func mergedSyslogCatalogs(t *testing.T) map[string]*SyslogCatalog {
	t.Helper()
	universal, err := LoadEmbeddedSyslogCatalog()
	if err != nil {
		t.Fatal(err)
	}
	perType, err := ScanPerTypeSyslogCatalogs(universal, "resources")
	if err != nil {
		t.Fatal(err)
	}
	if len(perType) == 0 {
		t.Fatal("no per-type syslog catalog found, so the overlays are not checked")
	}
	perType[universalCatalogLabel] = universal
	return perType
}

// TestShippedCatalogsScheduleNoRestart pins the exact set of entries every
// shipped catalog can draw at random. An entry that announces a restart must
// not be in it: a background coldStart from a device that never restarted is
// what a test waiting for a real one would accept. The sets are spelled out,
// so a new entry has to be sorted into "chatter" or "event" by hand.
func TestShippedCatalogsScheduleNoRestart(t *testing.T) {
	junosTraps := []string{
		"authenticationFailure", "jnxFanFailure", "jnxFruFailed", "jnxFruInsertion",
		"jnxFruPowerOff", "jnxFruRemoval", "jnxOverTemperature", "jnxPowerSupplyFailure",
	}
	wantTraps := map[string][]string{
		universalCatalogLabel: {"authenticationFailure"},
		"ciena_waveserver5":   {"authenticationFailure"},
		"cisco_ios": {
			"authenticationFailure", "cefcFanTrayStatusChangeNotif", "cefcModuleStatusChange",
			"ciscoConfigManEvent", "ciscoEntSensorThresholdNotification",
			"ciscoEnvMonSupplyStatusChangeNotif", "ciscoEnvMonTemperatureNotification",
			"ciscoFlashDeviceChangeTrap",
		},
		"juniper_mx10004": junosTraps,
		"juniper_mx240":   junosTraps,
	}
	gotTraps := map[string][]string{}
	for label, cat := range mergedTrapCatalogs(t) {
		for _, e := range cat.schedEntries {
			gotTraps[label] = append(gotTraps[label], e.Name)
		}
	}
	compareScheduled(t, "trap", gotTraps, wantTraps)

	generic := []string{"auth-failure", "auth-success", "config-change"}
	junosSyslog := append([]string{
		"juniper-chassisd-eeprom-fail", "juniper-chassisd-temp-critical",
		"juniper-license-expired", "juniper-mib2d-encaps-mismatch", "juniper-ui-commit-complete",
	}, generic...)
	wantSyslog := map[string][]string{
		universalCatalogLabel: generic,
		"ciena_waveserver5":   generic,
		"cisco_asr9902":       append([]string{"xr-config-commit"}, generic...),
		"cisco_ios":           append([]string{"cisco-envmon-temp-ok", "cisco-sys-config"}, generic...),
		"juniper_mx10004":     junosSyslog,
		"juniper_mx240":       junosSyslog,
	}
	gotSyslog := map[string][]string{}
	for label, cat := range mergedSyslogCatalogs(t) {
		for _, e := range cat.schedEntries {
			gotSyslog[label] = append(gotSyslog[label], e.Name)
		}
	}
	compareScheduled(t, "syslog", gotSyslog, wantSyslog)
}

func compareScheduled(t *testing.T, protocol string, got, want map[string][]string) {
	t.Helper()
	labels := map[string]struct{}{}
	for label := range got {
		labels[label] = struct{}{}
	}
	for label := range want {
		labels[label] = struct{}{}
	}
	for _, label := range slices.Sorted(maps.Keys(labels)) {
		g, w := slices.Sorted(slices.Values(got[label])), slices.Sorted(slices.Values(want[label]))
		if !slices.Equal(g, w) {
			t.Errorf("%s catalog %s schedules %v, want %v", protocol, label, g, w)
		}
	}
}

// TestRestartRolesSelectTheRightEntries pins what each restart role selects on
// every shipped catalog. cold-start and warm-start name one kind of restart;
// restart is for a message sent after either kind. Vendor entries replace the
// universal ones role by role, so a cisco_ios device sends its own restart
// message and not the generic one too.
func TestRestartRolesSelectTheRightEntries(t *testing.T) {
	roles := []string{roleColdStart, roleWarmStart, roleRestart}

	for label, cat := range mergedTrapCatalogs(t) {
		want := map[string][]string{
			roleColdStart: {"coldStart"},
			roleWarmStart: {"warmStart"},
			roleRestart:   nil, // SNMPv2-MIB has one trap per kind and none for both
		}
		for _, role := range roles {
			if got := names(cat.EntriesByRole(role)); !slices.Equal(got, want[role]) {
				t.Errorf("trap catalog %s, role %s: got %v, want %v", label, role, got, want[role])
			}
		}
	}

	for label, cat := range mergedSyslogCatalogs(t) {
		want := map[string][]string{roleRestart: {"system-restart"}}
		if label == "cisco_ios" {
			want = map[string][]string{
				roleRestart:   {"cisco-sys-restart"},
				roleColdStart: {"cisco-snmp-coldstart"},
			}
		}
		for _, role := range roles {
			if got := names2(cat.EntriesByRole(role)); !slices.Equal(got, want[role]) {
				t.Errorf("syslog catalog %s, role %s: got %v, want %v", label, role, got, want[role])
			}
		}
	}
}

// TestUntaggedStateTrapWarnsWithItsRole loads one entry per trap OID that
// reports a state change, without a role, and checks that the load succeeds
// and the warning names the notification and the role to add. With the role
// there is no warning.
func TestUntaggedStateTrapWarnsWithItsRole(t *testing.T) {
	cases := []struct{ oid, name, role string }{
		{"1.3.6.1.6.3.1.1.5.1", "coldStart", "cold-start"},
		{"1.3.6.1.6.3.1.1.5.2", "warmStart", "warm-start"},
		{"1.3.6.1.6.3.1.1.5.3", "linkDown", "link-down"},
		{"1.3.6.1.6.3.1.1.5.4", "linkUp", "link-up"},
		{"1.3.6.1.6.3.1.1.5.5", "authenticationFailure", ""}, // authenticationFailure reports no state
	}
	load := func(oid, role string) string {
		return captureLog(t, func() {
			body := `{"traps":[{"name":"x","snmpTrapOID":"` + oid + `","role":"` + role + `"}]}`
			if _, err := parseCatalog([]byte(body), "<test>"); err != nil {
				t.Errorf("%s with role %q: %v", oid, role, err)
			}
		})
	}
	for _, tc := range cases {
		untagged := load(tc.oid, "")
		if tc.role == "" {
			if untagged != "" {
				t.Errorf("%s: unexpected warning %q", tc.oid, untagged)
			}
			continue
		}
		if !strings.Contains(untagged, `add "role":"`+tc.role+`"`) {
			t.Errorf("%s: warning %q does not name role %q", tc.oid, untagged, tc.role)
		}
		if !strings.Contains(untagged, "has the "+tc.name+" snmpTrapOID") {
			t.Errorf("%s: warning %q does not name %s", tc.oid, untagged, tc.name)
		}
		if tagged := load(tc.oid, tc.role); tagged != "" {
			t.Errorf("%s with role %q: unexpected warning %q", tc.oid, tc.role, tagged)
		}
	}
}
