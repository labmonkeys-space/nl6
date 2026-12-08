/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// The cisco_catalyst_9500 profile is a fixed C9500-48Y4C: 48 x 25G SFP28 ports
// and 4 x 100G QSFP28 uplinks, numbered 1/0/1 to 1/0/52 on one switch.
const (
	c9500Profile     = "cisco_catalyst_9500.json"
	c9500PortCount   = 52
	c9500FirstUplink = 49 // ifIndex of the first HundredGigE port
)

// c9500PortName is the long interface name the C9500-48Y4C gives the port at
// ifIndex (1 to 52), as ifDescr and entPhysicalName carry it.
func c9500PortName(ifIndex int) string {
	if ifIndex >= c9500FirstUplink {
		return fmt.Sprintf("HundredGigE1/0/%d", ifIndex)
	}
	return fmt.Sprintf("TwentyFiveGigE1/0/%d", ifIndex)
}

// c9500ShortPortName is the abbreviated name IOS XE serves as ifName and uses
// in CDP and LLDP output.
func c9500ShortPortName(ifIndex int) string {
	if ifIndex >= c9500FirstUplink {
		return fmt.Sprintf("Hu1/0/%d", ifIndex)
	}
	return fmt.Sprintf("Twe1/0/%d", ifIndex)
}

func TestCatalyst9500IsAFixed48Y4C(t *testing.T) {
	rows := map[string]string{}
	for _, e := range shippedSNMPEntries(t) {
		if e.Profile == c9500Profile {
			rows[e.OID] = e.Value
		}
	}
	if len(rows) == 0 {
		t.Fatalf("no %s rows in the shipped corpus", c9500Profile)
	}

	// countColumn counts the rows under one column prefix, so a stray 53rd
	// row fails as surely as a missing one.
	countColumn := func(col string) int {
		n := 0
		for oid := range rows {
			if strings.HasPrefix(oid, col+".") {
				n++
			}
		}
		return n
	}
	want := func(oid, value string) {
		t.Helper()
		if got, ok := rows[oid]; !ok || got != value {
			t.Errorf("%s = %q (present %v), want %q", oid, got, ok, value)
		}
	}

	want(".1.3.6.1.2.1.2.1.0", strconv.Itoa(c9500PortCount))

	hundredGig := 0
	for i := 1; i <= c9500PortCount; i++ {
		want(fmt.Sprintf(".1.3.6.1.2.1.2.2.1.2.%d", i), c9500PortName(i))
		want(fmt.Sprintf(".1.3.6.1.2.1.31.1.1.1.1.%d", i), c9500ShortPortName(i))
		want(fmt.Sprintf(".1.3.6.1.2.1.2.2.1.3.%d", i), "6")
		want(fmt.Sprintf(".1.3.6.1.2.1.2.2.1.5.%d", i), "4294967295")
		speed := "25000"
		if i >= c9500FirstUplink {
			speed = "100000"
		}
		want(fmt.Sprintf(".1.3.6.1.2.1.31.1.1.1.15.%d", i), speed)
		if _, ok := rows[fmt.Sprintf(".1.3.6.1.2.1.31.1.1.1.6.%d", i)]; !ok {
			t.Errorf("ifHCInOctets.%d is missing, so the engine does not drive port %d", i, i)
		}

		ent := 1000 + i
		want(fmt.Sprintf(".1.3.6.1.2.1.47.1.1.1.1.2.%d", ent), c9500PortName(i))
		want(fmt.Sprintf(".1.3.6.1.2.1.47.1.1.1.1.7.%d", ent), c9500PortName(i))
		want(fmt.Sprintf(".1.3.6.1.2.1.47.1.1.1.1.5.%d", ent), "10")
		want(fmt.Sprintf(".1.3.6.1.2.1.47.1.1.1.1.14.%d", ent), c9500PortName(i)) // entPhysicalAlias
		want(fmt.Sprintf(".1.3.6.1.2.1.47.1.1.1.1.4.%d", ent), "1")               // entPhysicalContainedIn: the chassis
		want(fmt.Sprintf(".1.3.6.1.2.1.47.1.1.1.1.6.%d", ent), strconv.Itoa(i))   // entPhysicalParentRelPos
		want(fmt.Sprintf(".1.3.6.1.2.1.47.1.1.1.1.3.%d", ent), "0.0")             // entPhysicalVendorType
		want(fmt.Sprintf(".1.3.6.1.2.1.47.1.3.2.1.2.%d.0", ent), fmt.Sprintf("1.3.6.1.2.1.2.2.1.1.%d", i))
		if strings.HasPrefix(rows[fmt.Sprintf(".1.3.6.1.2.1.2.2.1.2.%d", i)], "HundredGigE") {
			hundredGig++
		}
	}
	if hundredGig != 4 {
		t.Errorf("%d HundredGigE ports, want 4", hundredGig)
	}

	// The uplinks copy port 48's MTU and admin/oper state, and their MACs
	// continue the profile's sequence after port 48's 00:1b:17:00:01:30.
	// They carry no description.
	for i := c9500FirstUplink; i <= c9500PortCount; i++ {
		for _, col := range []string{"4", "7", "8"} { // ifMtu, ifAdminStatus, ifOperStatus
			want(fmt.Sprintf(".1.3.6.1.2.1.2.2.1.%s.%d", col, i), rows[".1.3.6.1.2.1.2.2.1."+col+".48"])
		}
		want(fmt.Sprintf(".1.3.6.1.2.1.2.2.1.6.%d", i), fmt.Sprintf("00:1b:17:00:01:%02x", 0x30+i-48))
		want(fmt.Sprintf(".1.3.6.1.2.1.31.1.1.1.18.%d", i), "") // ifAlias
	}
	want(".1.3.6.1.2.1.2.2.1.4.48", "1500")
	want(".1.3.6.1.2.1.2.2.1.7.48", "1")
	want(".1.3.6.1.2.1.2.2.1.8.48", "1")

	// Counts, so a row beyond port 52 fails too. The entPhysical columns
	// that want c9500PortCount + 1 also carry the chassis row 1.
	for col, n := range map[string]int{
		".1.3.6.1.2.1.2.2.1.1":       c9500PortCount,     // ifIndex
		".1.3.6.1.2.1.2.2.1.2":       c9500PortCount,     // ifDescr
		".1.3.6.1.2.1.2.2.1.3":       c9500PortCount,     // ifType
		".1.3.6.1.2.1.2.2.1.4":       c9500PortCount,     // ifMtu
		".1.3.6.1.2.1.2.2.1.5":       c9500PortCount,     // ifSpeed
		".1.3.6.1.2.1.2.2.1.6":       c9500PortCount,     // ifPhysAddress
		".1.3.6.1.2.1.2.2.1.7":       c9500PortCount,     // ifAdminStatus
		".1.3.6.1.2.1.2.2.1.8":       c9500PortCount,     // ifOperStatus
		".1.3.6.1.2.1.31.1.1.1.1":    c9500PortCount,     // ifName
		".1.3.6.1.2.1.31.1.1.1.6":    c9500PortCount,     // ifHCInOctets
		".1.3.6.1.2.1.31.1.1.1.10":   c9500PortCount,     // ifHCOutOctets
		".1.3.6.1.2.1.31.1.1.1.15":   c9500PortCount,     // ifHighSpeed
		".1.3.6.1.2.1.31.1.1.1.18":   c9500PortCount,     // ifAlias
		".1.3.6.1.2.1.47.1.1.1.1.2":  c9500PortCount + 1, // entPhysicalDescr
		".1.3.6.1.2.1.47.1.1.1.1.3":  c9500PortCount + 1, // entPhysicalVendorType
		".1.3.6.1.2.1.47.1.1.1.1.4":  c9500PortCount + 1, // entPhysicalContainedIn
		".1.3.6.1.2.1.47.1.1.1.1.5":  c9500PortCount + 1, // entPhysicalClass
		".1.3.6.1.2.1.47.1.1.1.1.6":  c9500PortCount + 1, // entPhysicalParentRelPos
		".1.3.6.1.2.1.47.1.1.1.1.7":  c9500PortCount,     // entPhysicalName
		".1.3.6.1.2.1.47.1.1.1.1.8":  c9500PortCount,     // entPhysicalHardwareRev
		".1.3.6.1.2.1.47.1.1.1.1.9":  c9500PortCount + 1, // entPhysicalFirmwareRev
		".1.3.6.1.2.1.47.1.1.1.1.10": c9500PortCount,     // entPhysicalSoftwareRev
		".1.3.6.1.2.1.47.1.1.1.1.11": c9500PortCount,     // entPhysicalSerialNum
		".1.3.6.1.2.1.47.1.1.1.1.12": c9500PortCount + 1, // entPhysicalMfgName
		".1.3.6.1.2.1.47.1.1.1.1.13": c9500PortCount + 1, // entPhysicalModelName
		".1.3.6.1.2.1.47.1.1.1.1.14": c9500PortCount,     // entPhysicalAlias
		".1.3.6.1.2.1.47.1.1.1.1.15": c9500PortCount,     // entPhysicalAssetID
		".1.3.6.1.2.1.47.1.1.1.1.16": c9500PortCount,     // entPhysicalIsFRU
		".1.3.6.1.2.1.47.1.3.2.1.2":  c9500PortCount,     // entAliasMappingIdentifier
	} {
		if got := countColumn(col); got != n {
			t.Errorf("%s has %d rows, want %d", col, got, n)
		}
	}

	ipIfIndexes := 0
	for oid, v := range rows {
		if strings.Contains(v, "GigabitEthernet") {
			t.Errorf("%s = %q still names a GigabitEthernet port", oid, v)
		}
		if strings.HasPrefix(oid, ".1.3.6.1.2.1.4.20.1.2.") || strings.HasPrefix(oid, ".1.3.6.1.2.1.4.21.1.2.") {
			ipIfIndexes++
			if n, err := strconv.Atoi(v); err != nil || n < 1 || n > c9500PortCount {
				t.Errorf("%s = %q points at no port", oid, v)
			}
		}
	}
	if ipIfIndexes != 3 {
		t.Errorf("%d ipAdEntIfIndex and ipRouteIfIndex rows checked, want 3", ipIfIndexes)
	}

	// Boot check: the engine drives each uplink's HC counter at its 100G rate.
	// The engine runs each port at 60 to 100 % of its ifHighSpeed, so a 100G
	// port moves at least 60 Gb/s and a 25G port at most 25 Gb/s, whatever
	// the per-port phase. Only a 100G port can move more than a 25G port's
	// ceiling in 60 s.
	srv := deviceForProfileWithMetrics(t, c9500Profile)
	ic := srv.device.metricsCycler.ifCounters.Load()
	advance := func(ifIndex int) uint64 {
		t.Helper()
		oid := fmt.Sprintf(".1.3.6.1.2.1.31.1.1.1.6.%d", ifIndex)
		before, err1 := strconv.ParseUint(ic.GetDynamicAt(oid, 10), 10, 64)
		after, err2 := strconv.ParseUint(ic.GetDynamicAt(oid, 70), 10, 64)
		if err1 != nil || err2 != nil {
			t.Fatalf("ifHCInOctets.%d is not served by the engine: %v, %v", ifIndex, err1, err2)
		}
		if after <= before {
			t.Errorf("ifHCInOctets.%d did not advance: %d then %d", ifIndex, before, after)
		}
		return after - before
	}
	const max25GOctets = 25e9 / 8 * 60 // the most a 25G port can move in 60 s
	for i := c9500FirstUplink; i <= c9500PortCount; i++ {
		if uplink := advance(i); float64(uplink) <= max25GOctets {
			t.Errorf("ifHCInOctets.%d advanced %d octets in 60 s, no more than a 25G port can (%.0f)", i, uplink, max25GOctets)
		}
	}
	if port1 := advance(1); float64(port1) > max25GOctets {
		t.Errorf("ifHCInOctets.1 advanced %d octets in 60 s, more than a 25G port can (%.0f)", port1, max25GOctets)
	}
}
