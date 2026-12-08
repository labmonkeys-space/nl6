/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	inventoryPID     = regexp.MustCompile(`PID: (\S+)`)
	inventorySN      = regexp.MustCompile(`SN: (\S+)`)
	powerDetailHdr   = regexp.MustCompile(`(?m)^(PS\d+):\s+(\S+)`)
	powerInputWatts  = regexp.MustCompile(`Input:\s+(\d+)W\b`)
	powerSerial      = regexp.MustCompile(`Serial Number: (\S+)`)
	powerLoad        = regexp.MustCompile(`Load: (\d+)% \((\d+)W of (\d+)W\)`)
	envCapacityRe    = regexp.MustCompile(`(\d+) W\b`)
)

// tableRows returns the fields of each data row of a fixed-width CLI table.
// The table starts after the first line of dashes below the line that starts
// with header, and ends at the first blank line.
func tableRows(response, header string) (headerSeen bool, rows [][]string) {
	lines := strings.Split(response, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, header) {
			continue
		}
		headerSeen = true
		if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "---") {
			return headerSeen, nil
		}
		for _, row := range lines[i+2:] {
			if strings.TrimSpace(row) == "" {
				break
			}
			rows = append(rows, strings.Fields(row))
		}
		break
	}
	return headerSeen, rows
}

// c9500Part reports whether a PID is a Catalyst 9500 part.
func c9500Part(pid string) bool {
	return strings.HasPrefix(pid, "C9500-") || strings.HasPrefix(pid, "C9K-")
}

// c9500PowerProblems checks the power supplies that `show inventory`,
// `show power` and `show environment all` name for the Catalyst 9500. It
// returns one message per problem. A command that yields nothing is a
// problem, so the check cannot pass by reading nothing.
func c9500PowerProblems(inventory, power, environment string) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	// show inventory: every PID is a C9500 part. Power entries are those
	// whose NAME says "Power Supply".
	allPIDs := inventoryPID.FindAllStringSubmatch(inventory, -1)
	if len(allPIDs) == 0 {
		add("show inventory names no PID")
	}
	for _, m := range allPIDs {
		if !c9500Part(m[1]) {
			add("show inventory names PID %s, which is not a Catalyst 9500 part", m[1])
		}
	}
	var invParts, invSerials []string
	for _, block := range strings.Split(inventory, "\n\n") {
		name, _, _ := strings.Cut(block, "\n")
		if !strings.Contains(name, "Power Supply") {
			continue
		}
		if m := inventoryPID.FindStringSubmatch(block); m != nil {
			invParts = append(invParts, m[1])
		}
		if m := inventorySN.FindStringSubmatch(block); m != nil {
			invSerials = append(invSerials, m[1])
		}
	}
	if len(invParts) == 0 {
		add("show inventory lists no power supply entry")
	}
	if len(invSerials) != len(invParts) {
		add("show inventory lists %d power supply serials for %d supplies", len(invSerials), len(invParts))
	}

	// show power: the status table's bay and model columns, plus the detailed
	// section's bay/model headers, serials and Input wattage.
	_, powerRows := tableRows(power, "PS ")
	if len(powerRows) == 0 {
		add("show power has no power supply status rows")
	}
	var powerBays, powerParts []string
	for _, row := range powerRows {
		if len(row) < 2 {
			add("show power status row %q has no model", strings.Join(row, " "))
			continue
		}
		powerBays = append(powerBays, row[0])
		powerParts = append(powerParts, row[1])
		if !c9500Part(row[1]) {
			add("show power names model %s, which is not a Catalyst 9500 part", row[1])
		}
	}
	var detailBays, detailParts []string
	for _, m := range powerDetailHdr.FindAllStringSubmatch(power, -1) {
		detailBays = append(detailBays, m[1])
		detailParts = append(detailParts, m[2])
		if !c9500Part(m[2]) {
			add("show power detail names model %s, which is not a Catalyst 9500 part", m[2])
		}
	}
	if !slices.Equal(powerBays, detailBays) || !slices.Equal(powerParts, detailParts) {
		add("show power detail headers differ from status table: status %v/%v, detail %v/%v",
			powerBays, powerParts, detailBays, detailParts)
	}
	var powerSerials []string
	for _, m := range powerSerial.FindAllStringSubmatch(power, -1) {
		powerSerials = append(powerSerials, m[1])
	}
	if !slices.Equal(invSerials, powerSerials) {
		add("power supply serials differ: show inventory %v, show power %v", invSerials, powerSerials)
	}

	// show environment all: the power table must have the column layout
	// Cisco documents for the C9500 power table (Supply / Model No / Type /
	// Capacity / Status / Fan States), so a parser of that layout works.
	headerSeen, envRows := tableRows(environment, "Supply  Model No")
	if !headerSeen {
		add("show environment all has no power table header starting %q", "Supply  Model No")
	}
	if len(envRows) == 0 {
		add("show environment all has no power supply rows")
	}
	var envBays, envParts []string
	envCapacities := make([]int, 0, len(envRows))
	for _, row := range envRows {
		if len(row) < 2 {
			add("show environment all power row %q has no model", strings.Join(row, " "))
			continue
		}
		envBays = append(envBays, row[0])
		envParts = append(envParts, row[1])
		if !c9500Part(row[1]) {
			add("show environment all names model %s, which is not a Catalyst 9500 part", row[1])
		}
		capWatts := 0
		if m := envCapacityRe.FindStringSubmatch(strings.Join(row, " ")); m != nil {
			capWatts, _ = strconv.Atoi(m[1])
		}
		if capWatts <= 0 {
			add("show environment all power row %s states no positive capacity", row[0])
		}
		envCapacities = append(envCapacities, capWatts)
	}

	// The three commands describe the same power supplies. Sorted lists keep
	// duplicates, so the number of supplies must match too.
	invSorted := slices.Sorted(slices.Values(invParts))
	powerSorted := slices.Sorted(slices.Values(powerParts))
	envSorted := slices.Sorted(slices.Values(envParts))
	if !slices.Equal(invSorted, powerSorted) || !slices.Equal(invSorted, envSorted) {
		add("power supply parts differ: show inventory %v, show power %v, show environment all %v",
			invSorted, powerSorted, envSorted)
	}
	if !slices.Equal(powerBays, envBays) {
		add("power supply bays differ: show power %v, show environment all %v", powerBays, envBays)
	}

	// show power Input wattage and loads match each supply's capacity and percentage.
	inputs := powerInputWatts.FindAllStringSubmatch(power, -1)
	if len(inputs) != len(powerParts) {
		add("show power states %d Input wattage lines for %d supplies", len(inputs), len(powerParts))
	}
	for i, m := range inputs {
		watts, _ := strconv.Atoi(m[1])
		if i < len(envCapacities) && envCapacities[i] > 0 && watts != envCapacities[i] {
			add("show power Input %dW for supply %d differs from %dW in show environment all",
				watts, i, envCapacities[i])
		}
	}
	loads := powerLoad.FindAllStringSubmatch(power, -1)
	if len(loads) == 0 {
		add("show power states no load figure")
	} else if len(loads) != len(powerParts) {
		add("show power states %d load figures for %d supplies", len(loads), len(powerParts))
	}
	for i, m := range loads {
		pct, _ := strconv.Atoi(m[1])
		watts, _ := strconv.Atoi(m[2])
		of, _ := strconv.Atoi(m[3])
		if of <= 0 {
			add("show power load %s states non-positive capacity %dW", m[0], of)
			continue
		}
		if i < len(envCapacities) && envCapacities[i] > 0 && of != envCapacities[i] {
			add("show power load %s states %dW capacity, differing from the %dW of show environment all",
				m[0], of, envCapacities[i])
		}
		if watts > of {
			add("show power load %s exceeds its capacity", m[0])
		}
		if int(math.Round(float64(watts)*100/float64(of))) != pct {
			add("show power load %s: %dW of %dW is not %d%%", m[0], watts, of, pct)
		}
	}
	return problems
}

func TestCatalyst9500CLINamesItsOwnHardware(t *testing.T) {
	const entPhysicalModelName1 = "1.3.6.1.2.1.47.1.1.1.1.13.1"
	model := shippedSNMPValue(t, "cisco_catalyst_9500", entPhysicalModelName1)
	seen := map[string]bool{"show module": false, "show inventory": false}
	responses := map[string]string{}
	for _, r := range shippedSSHResources(t)["cisco_catalyst_9500.json"] {
		responses[r.Command] = r.Response
		if _, named := seen[r.Command]; named {
			seen[r.Command] = true
			if !strings.Contains(r.Response, model) {
				t.Errorf("%s does not name the SNMP model %s", r.Command, model)
			}
		}
		// A CDP neighbor is another device, so its platform is not ours.
		if strings.HasPrefix(r.Command, "show cdp") {
			continue
		}
		for _, foreign := range []string{"Line Card", "C9300"} {
			if strings.Contains(r.Response, foreign) {
				t.Errorf("%s names %q, which is not Catalyst 9500 hardware", r.Command, foreign)
			}
		}
	}
	for _, command := range slices.Sorted(maps.Keys(seen)) {
		if !seen[command] {
			t.Errorf("cisco_catalyst_9500 ships no %s, so the model check reads nothing", command)
		}
	}
	for _, p := range c9500PowerProblems(responses["show inventory"], responses["show power"], responses["show environment all"]) {
		t.Error(p)
	}
}

func TestCatalyst9500PowerProblemsRefuseBadSupplies(t *testing.T) {
	// The shipped texts are the good baseline. Each case breaks one thing in it.
	responses := map[string]string{}
	for _, r := range shippedSSHResources(t)["cisco_catalyst_9500.json"] {
		responses[r.Command] = r.Response
	}
	inventory, power, environment := responses["show inventory"], responses["show power"], responses["show environment all"]
	const foreign = "PWR-C1-1100WAC" // a Catalyst 9300 power supply
	cases := []struct {
		name                          string
		inventory, power, environment string
		want                          string // a substring of the one expected message; empty for none
	}{
		{"shipped texts", inventory, power, environment, ""},
		{"foreign PID in show inventory",
			strings.Replace(inventory, "PID: C9K-PWR-650WAC-R  , VID: V01  , SN: DCB2134L5GT", "PID: "+foreign+" , VID: V01  , SN: DCB2134L5GT", 1),
			power, environment, "show inventory names PID " + foreign},
		{"foreign model in show power", inventory,
			strings.Replace(power, "PS1  C9K-PWR-650WAC-R AC", "PS1  "+foreign+" AC", 1),
			environment, "show power names model " + foreign},
		{"foreign model in show environment", inventory, power,
			strings.Replace(environment, "PS1     C9K-PWR-650WAC-R", "PS1     "+foreign, 1),
			"show environment all names model " + foreign},
		{"serial differs between inventory and show power", inventory,
			strings.Replace(power, "DCB2134L5GU", "DCB2134L5GX", 1), environment, "serials differ"},
		{"load above capacity", inventory,
			strings.Replace(power, "Load: 36% (234W of 650W)", "Load: 100% (700W of 700W)", 1),
			environment, "differing from the 650W"},
		{"foreign model in show power detail", inventory,
			strings.Replace(power, "PS0: C9K-PWR-650WAC-R", "PS0: "+foreign, 1),
			environment, "show power detail names model " + foreign},
		{"wrong Input wattage in show power detail", inventory,
			strings.Replace(power, "Input: 650W AC", "Input: 1100W AC", 1),
			environment, "show power Input 1100W"},
		{"first environment row has wrong capacity while second is right", inventory, power,
			strings.Replace(environment, "PS0     C9K-PWR-650WAC-R      AC    650 W", "PS0     C9K-PWR-650WAC-R      AC    2800 W", 1),
			"differing from the 2800W"},
		{"first environment row has no capacity while second is right", inventory, power,
			strings.Replace(environment, "PS0     C9K-PWR-650WAC-R      AC    650 W", "PS0     C9K-PWR-650WAC-R      AC    n/a  ", 1),
			"power row PS0 states no positive capacity"},
		{"zero-capacity load figure", inventory,
			strings.Replace(power, "Load: 36% (234W of 650W)", "Load: 99% (0W of 0W)", 1),
			environment, "non-positive capacity"},
		{"bay names differ between show power and show environment", inventory,
			strings.Replace(power, "PS0  C9K-PWR-650WAC-R", "1    C9K-PWR-650WAC-R", 1),
			environment, "power supply bays differ"},
		{"missing serial on both inventory and show power",
			strings.Replace(inventory, ", SN: DCB2134L5GU", "", 1),
			strings.Replace(power, "  Serial Number: DCB2134L5GU\n", "", 1),
			environment, "serials for 2 supplies"},
		{"missing load line on one supply", inventory,
			strings.Replace(power, "  Load: 32% (208W of 650W)", "", 1),
			environment, "1 load figures for 2 supplies"},
		{"percentage does not match the watts", inventory,
			strings.Replace(power, "Load: 36% (234W of 650W)", "Load: 40% (234W of 650W)", 1),
			environment, "is not 40%"},
		{"old environment layout", inventory, power,
			strings.Replace(environment, "Supply  Model No", "Supply  Model", 1), "no power table header"},
		{"empty show inventory", "", power, environment, "show inventory names no PID"},
		{"empty show power", inventory, "", environment, "show power has no power supply status rows"},
		{"empty show environment", inventory, power, "", "show environment all has no power table header"},
		{"C9500 part differs in one command", inventory, power,
			strings.Replace(environment, "PS1     C9K-PWR-650WAC-R", "PS1     C9K-PWR-930WDC-R", 1),
			"power supply parts differ"},
		{"supply missing from the environment table", inventory, power,
			strings.Replace(environment, "\nPS1     C9K-PWR-650WAC-R      AC    650 W     ok         good  good", "", 1),
			"power supply parts differ"},
		{"load watts exceed its own capacity", inventory,
			strings.Replace(power, "Load: 36% (234W of 650W)", "Load: 108% (700W of 650W)", 1),
			environment, "exceeds its capacity"},
	}
	for _, c := range cases {
		msgs := c9500PowerProblems(c.inventory, c.power, c.environment)
		if c.want == "" {
			if len(msgs) != 0 {
				t.Errorf("%s: want no message, got %v", c.name, msgs)
			}
			continue
		}
		found := false
		for _, m := range msgs {
			found = found || strings.Contains(m, c.want)
		}
		if !found {
			t.Errorf("%s: want a message containing %q, got %v", c.name, c.want, msgs)
		}
	}
}
