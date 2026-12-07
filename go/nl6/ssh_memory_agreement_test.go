/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// memoryLine matches a line that looks like it states a memory total.
var memoryLine = regexp.MustCompile(`(?i)\b(total|physical|main|system)\b.*\bmem|mem(ory)?\s*(size)?\s*:\s*\d|\bMemTotal\s*:|\bRAM:\s*\d|\bDRAM\b|\brealmem\b|^memory\s+\d|^Processor\s+\d`)

// notATotal marks a memory line that is not a total. It starts with a partial
// label (free, used, available, ...), or it is a bare "Memory: 92%" or
// "Memory: 52°C" reading. A line that merely mentions such a word is not
// exempt, so "Total Memory: 16 GiB (62% used)" still has to parse. A line with
// no digit at all (a heading) is not a total either.
var notATotal = regexp.MustCompile(`(?i)^\s*(?:(?:MiB |KiB )?swap|free|avail|available|used|utilized|reserved|wired|active|inactive|cache|application|overall|memory utilization)\b|^\s*memory\s*:\s*[\d.]+\s*(?:%|°C)`)

// totalFormat is one CLI spelling of a memory total. Group 1 is the number and
// unit converts it to bytes. A format with a command applies to that command
// only. A pool format reads a memory pool row, which is held to the pool size
// CISCO-MEMORY-POOL-MIB serves (poolSizeBytes32), not to the whole memory.
type totalFormat struct {
	command string
	re      *regexp.Regexp
	unit    float64
	pool    bool
}

// Printed units, in bytes.
const (
	bytesPerKB    = 1024
	bytesPerMB    = 1024 * bytesPerKB
	bytesPerGB    = 1024 * bytesPerMB
	bytesPerTB    = 1024 * bytesPerGB
	bytesPerFrame = 4 * bytesPerKB // AIX svmon frame
)

var totalFormats = []totalFormat{
	// Arista, Junos, D-Link, Nokia, Catalyst: "Total memory: 8097512 kB".
	{"", regexp.MustCompile(`(?i)^\s*total (?:physical |system )?memory\s*:\s*(\d+)\s*kB\b`), bytesPerKB, false},
	{"", regexp.MustCompile(`(?i)^\s*total (?:physical |system )?memory\s*:\s*(\d+)\s*MB\b`), bytesPerMB, false},
	{"", regexp.MustCompile(`(?i)^\s*total (?:physical |system )?memory\s*:\s*(\d+)\s*GB\b`), bytesPerGB, false},
	// IOS XR and IX "show version": "2048 Mbytes of main memory", "with 16GB memory".
	{"", regexp.MustCompile(`^(\d+) Mbytes of main memory`), bytesPerMB, false},
	{"", regexp.MustCompile(`\bwith (\d+)GB memory`), bytesPerGB, false},
	// NX-OS: "with 16777216 kB of memory."
	{"", regexp.MustCompile(`\bwith (\d+) kB of memory`), bytesPerKB, false},
	{"", regexp.MustCompile(`^Physical Memory:\s*(\d+)M total`), bytesPerMB, false},
	// Check Point, NetApp.
	{"", regexp.MustCompile(`^RAM:\s*(\d+) KB total`), bytesPerKB, false},
	{"", regexp.MustCompile(`^RAM:\s*(\d+) GB\b`), bytesPerGB, false},
	// Junos "show chassis routing-engine": "DRAM  65536 MB (...)".
	{"", regexp.MustCompile(`^\s*DRAM\s+(\d+) MB\b`), bytesPerMB, false},
	// Huawei VRP, NEC.
	{"", regexp.MustCompile(`^Memory\s+Size\s*:\s*(\d+) M bytes`), bytesPerMB, false},
	{"", regexp.MustCompile(`^Memory: (\d+)MB$`), bytesPerMB, false},
	// AIX.
	{"", regexp.MustCompile(`^(?:Good )?Memory Size: (\d+) GB`), bytesPerGB, false},
	{"", regexp.MustCompile(`^realmem (\d+) `), bytesPerKB, false},
	{"svmon -G", regexp.MustCompile(`^memory\s+(\d+)\s`), bytesPerFrame, false},
	// Linux /proc/meminfo: "MemTotal:       134217728 kB".
	{"", regexp.MustCompile(`^MemTotal:\s+(\d+) kB$`), bytesPerKB, false},
	// Cisco IOS "show memory ...": Processor pool row, Total(b) in bytes.
	{"", regexp.MustCompile(`^Processor\s+(\d+)\s`), 1, true},
}

// freeHuman reads the Mem: row of "free -h" (125Gi, 1.0Ti) and top's
// "MiB Mem : 128000.0 total".
var (
	freeHuman = regexp.MustCompile(`^Mem:\s+([\d.]+)(Ki|Mi|Gi|Ti)\b`)
	topMiB    = regexp.MustCompile(`^MiB Mem :\s*([\d.]+) total`)
)

var freeUnit = map[string]float64{"Ki": bytesPerKB, "Mi": bytesPerMB, "Gi": bytesPerGB, "Ti": bytesPerTB}

// statedTotal is one memory total a CLI response states, in bytes. pool marks a
// memory pool row (see totalFormat).
type statedTotal struct {
	bytes int64
	pool  bool
}

// sshMemoryTotals returns every memory total the response states and whether
// every memory-looking line was either read as a total or recognised as
// carrying no size. An unrecognised line means a CLI format this parser does not
// know, which the agreement test treats as a failure.
func sshMemoryTotals(command, response string) (totals []statedTotal, recognised bool) {
	recognised = true
	for _, line := range strings.Split(response, "\n") {
		if v, ok := parseMemoryTotal(command, line); ok {
			totals = append(totals, v)
			continue
		}
		if memoryLine.MatchString(line) && !isNotATotal(line) {
			recognised = false
		}
	}
	return totals, recognised
}

func isNotATotal(line string) bool {
	return !strings.ContainsAny(line, "0123456789") || notATotal.MatchString(line)
}

func parseMemoryTotal(command, line string) (statedTotal, bool) {
	if m := freeHuman.FindStringSubmatch(line); m != nil {
		return bytesOf(m[1], freeUnit[m[2]], false)
	}
	if m := topMiB.FindStringSubmatch(line); m != nil {
		return bytesOf(m[1], bytesPerMB, false)
	}
	for _, f := range totalFormats {
		if f.command != "" && f.command != command {
			continue
		}
		if m := f.re.FindStringSubmatch(line); m != nil {
			return bytesOf(m[1], f.unit, f.pool)
		}
	}
	return statedTotal{}, false
}

// bytesOf converts a printed number in unit to bytes, rounded to the nearest
// byte.
func bytesOf(num string, unit float64, pool bool) (statedTotal, bool) {
	v, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return statedTotal{}, false
	}
	return statedTotal{bytes: int64(v*unit + 0.5), pool: pool}, true
}

// sshMemorySkip lists memory totals that are not the profile's own: a backup
// route engine or a line card. Key: profile|command|line prefix (raw, with its
// indentation). Value: why the line is exempt.
var sshMemorySkip = map[string]string{
	"juniper_mx10004|show system memory|  Total memory: 32768 MB": "line card (FPC) rows, not the routing engine",
	"juniper_mx10004|show chassis fpc|Slot State":                 "FPC table header, the DRAM column is per line card",
	"juniper_mx240|show chassis fpc|  Memory: 4096 MB DDR3":       "line card, not the routing engine",
}

type sshPart struct {
	SSH []SSHResource `json:"ssh"`
}

// shippedSSHResources returns profile -> every shipped SSH resource.
func shippedSSHResources(t *testing.T) map[string][]SSHResource {
	t.Helper()
	parts, err := filepath.Glob("resources/*/*.json")
	if err != nil || len(parts) == 0 {
		t.Fatalf("no resource parts found: %v", err)
	}
	out := map[string][]SSHResource{}
	for _, part := range parts {
		raw, err := os.ReadFile(part)
		if err != nil {
			t.Fatal(err)
		}
		var p sshPart
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("%s: %v", part, err)
		}
		profile := shippedProfileOf(part)
		out[profile] = append(out[profile], p.SSH...)
	}
	return out
}

// withoutSkipped drops the lines the skip list exempts for this profile and
// command, and reports which skip entries it used.
func withoutSkipped(profile, command, response string, used map[string]bool) string {
	name := strings.TrimSuffix(profile, ".json")
	var kept []string
	for _, line := range strings.Split(response, "\n") {
		skipped := false
		for key := range sshMemorySkip {
			parts := strings.SplitN(key, "|", 3)
			if parts[0] == name && parts[1] == command && strings.HasPrefix(line, parts[2]) {
				used[key] = true
				skipped = true
			}
		}
		if !skipped {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// checkSSHMemory returns one message per disagreement in the response. A
// memory total must be memTotalKB; a memory pool row must be the pool
// CISCO-MEMORY-POOL-MIB serves for that memory.
func checkSSHMemory(profile, command, response string, memTotalKB int64) []string {
	totals, ok := sshMemoryTotals(command, response)
	var msgs []string
	if !ok {
		for _, line := range strings.Split(response, "\n") {
			if _, parsed := parseMemoryTotal(command, line); !parsed && memoryLine.MatchString(line) && !isNotATotal(line) {
				msgs = append(msgs, profile+" "+command+": memory line not recognised: "+line)
			}
		}
	}
	for _, got := range totals {
		want, what := memTotalKB*1024, "memory total"
		if got.pool {
			want, what = poolSizeBytes32(memTotalKB), "memory pool"
		}
		if got.bytes != want {
			msgs = append(msgs, fmt.Sprintf("%s %s: states a %s of %d bytes, engine serves %d bytes",
				profile, command, what, got.bytes, want))
		}
	}
	return msgs
}

func TestSSHMemoryTotalsMatchTheEngine(t *testing.T) {
	used := map[string]bool{}
	stated := 0
	for profile, resources := range shippedSSHResources(t) {
		want := GetDeviceProfile(profile).MemTotalKB
		for _, r := range resources {
			response := withoutSkipped(profile, r.Command, r.Response, used)
			if totals, _ := sshMemoryTotals(r.Command, response); len(totals) > 0 {
				stated++
			}
			for _, msg := range checkSSHMemory(profile, r.Command, response, want) {
				t.Error(msg)
			}
		}
	}
	for key, reason := range sshMemorySkip {
		if !used[key] {
			t.Errorf("skip entry %q (%s) matches no shipped line", key, reason)
		}
	}
	if stated < 20 {
		t.Errorf("only %d responses state a memory total, the parsers have gone blind", stated)
	}
}

func TestSSHMemoryParserRefusesUnknownFormat(t *testing.T) {
	for _, response := range []string{
		"Total memory: 12 parsecs",
		"Total memory: 12 parsecs (40% used)",
		"KiB Mem :   131072 total,    35840 free,    43008 used",
		"Total Memory: 16 GiB (62% used)",
		"MemTotal:       131072 MB",
	} {
		if _, ok := sshMemoryTotals("show version", response); ok {
			t.Errorf("parser recognised %q", response)
		}
		if msgs := checkSSHMemory("x.json", "show version", response, 1); len(msgs) == 0 {
			t.Errorf("agreement check passed %q", response)
		}
	}
}
