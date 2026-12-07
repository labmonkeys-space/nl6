/*
 * Copyright The nl6 Authors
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
var memoryLine = regexp.MustCompile(`(?i)\b(total|physical|main|system)\b.*\bmem|mem(ory)?\s*(size)?\s*:\s*\d|\bMemTotal\s*:|\bRAM:\s*\d|\bDRAM\b|\brealmem\b|^memory\s+\d|^Processor\s+\d|\bmem(?:ory)?\b.*\btotal\b`)

// notATotal marks a memory line that starts with a partial label (free, used,
// available, ...). A line that merely mentions such a word is not exempt, so
// "Total Memory: 16 GiB (62% used)" still has to parse.
var notATotal = regexp.MustCompile(`(?i)^\s*(?:(?:MiB |KiB )?swap|free|avail|available|used|utilized|reserved|wired|active|inactive|cache|application)\b`)

// percentOrTemp matches a reading in % or °C.
var percentOrTemp = regexp.MustCompile(`[\d.]+\s*(?:%|°C)`)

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

// sshMemoryTotals returns every memory total the response states and every
// memory-looking line that was neither read as a total nor recognised as
// carrying no size. An unrecognised line means a CLI format this parser does not
// know, which the agreement test treats as a failure.
func sshMemoryTotals(command, response string) (totals []statedTotal, unrecognised []string) {
	for _, line := range strings.Split(response, "\n") {
		if v, ok := parseMemoryTotal(command, line); ok {
			totals = append(totals, v)
			continue
		}
		if memoryLine.MatchString(line) && !isNotATotal(line) {
			unrecognised = append(unrecognised, line)
		}
	}
	return totals, unrecognised
}

// isNotATotal reports a line that cannot state a memory size: a heading with no
// digit, a partial label, or a line whose every number is in % or °C.
func isNotATotal(line string) bool {
	return !strings.ContainsAny(line, "0123456789") ||
		notATotal.MatchString(line) ||
		!strings.ContainsAny(percentOrTemp.ReplaceAllString(line, ""), "0123456789")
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
// route engine or a line card. Key: profile|command|the whole raw line, with its
// indentation. Value: why the line is exempt.
var sshMemorySkip = map[string]string{
	"juniper_mx10004|show system memory|  Total memory: 32768 MB  Used: 6881 MB (21%)  Free: 25887 MB":                                 "line card (FPC) rows, not the routing engine",
	"juniper_mx10004|show system memory|  Total memory: 32768 MB  Used: 7864 MB (24%)  Free: 24904 MB":                                 "line card (FPC) rows, not the routing engine",
	"juniper_mx10004|show chassis fpc|Slot State            (C)  Total  Interrupt      1min   5min   15min  DRAM (MB) Heap     Buffer": "FPC table header, the DRAM column is per line card",
	"juniper_mx240|show chassis fpc|  Memory: 4096 MB DDR3":                                                                            "line card, not the routing engine",
}

// memoryCommands lists, per profile, the commands that state its memory total.
// The floor test fails when a listed command states none, and when a command
// states one without being listed.
var memoryCommands = map[string][]string{
	"arista_7280r3.json":       {"show version"},
	"asr9k.json":               {"show version"},
	"check_point_15600.json":   {"cpstat os -f all"},
	"cisco_catalyst_9500.json": {"show memory statistics", "show platform hardware memory brief"},
	"cisco_crs_x.json":         {"show version", "show memory summary"},
	"cisco_ios.json":           {"show memory"},
	"cisco_nexus_9500.json":    {"show version"},
	"dell_poweredge_r750.json": {"free -h"},
	"dlink_dgs3630.json":       {"show system"},
	"hpe_proliant_dl380.json":  {"free -h", "top -bn1 | head -5"},
	"huawei_ne8000.json":       {"display version"},
	"ibm_power_s922.json":      {"prtconf | head -15", "svmon -G", "lsattr -El sys0 -a realmem"},
	"juniper_mx10004.json":     {"show system memory", "show chassis routing-engine"},
	"juniper_mx240.json":       {"show chassis routing-engine", "show system memory"},
	"linux_server.json":        {"free -h", "top -bn1 | head -20", "cat /proc/meminfo | head -20"},
	"nec_ix3315.json":          {"show version", "show system"},
	"netapp_ontap.json":        {"version"},
	"nokia_7750_sr12.json":     {"show system information"},
	"nvidia_dgx_a100.json":     {"free -h"},
	"nvidia_dgx_h100.json":     {"free -h"},
	"nvidia_hgx_h200.json":     {"free -h"},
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

// statedMemory is what one SSH response states about memory once the skip
// list has dropped its exempt lines (see sshMemoryTotals).
type statedMemory struct {
	command      string
	totals       []statedTotal
	unrecognised []string
}

// memoryStatements reads every response of one profile in one pass. skip is
// keyed like sshMemorySkip. A skip key is marked in used only when its line
// would otherwise be checked: it parses as a total or is an unrecognised
// memory line.
func memoryStatements(profile string, resources []SSHResource, skip map[string]string, used map[string]bool) []statedMemory {
	name := strings.TrimSuffix(profile, ".json")
	var out []statedMemory
	for _, r := range resources {
		s := statedMemory{command: r.Command}
		for _, line := range strings.Split(r.Response, "\n") {
			totals, unrecognised := sshMemoryTotals(r.Command, line)
			key := name + "|" + r.Command + "|" + line
			if _, skipped := skip[key]; skipped {
				if len(totals)+len(unrecognised) > 0 {
					used[key] = true
				}
				continue
			}
			s.totals = append(s.totals, totals...)
			s.unrecognised = append(s.unrecognised, unrecognised...)
		}
		out = append(out, s)
	}
	return out
}

// checkSSHMemory returns one message per disagreement in one response. A
// memory total must be memTotalKB; a memory pool row must be the pool
// CISCO-MEMORY-POOL-MIB serves for that memory.
func checkSSHMemory(profile string, s statedMemory, memTotalKB int64) []string {
	var msgs []string
	for _, line := range s.unrecognised {
		msgs = append(msgs, profile+" "+s.command+": memory line not recognised: "+line)
	}
	for _, got := range s.totals {
		want, what := memTotalKB*1024, "memory total"
		if got.pool {
			want, what = poolSizeBytes32(memTotalKB), "memory pool"
		}
		if got.bytes != want {
			msgs = append(msgs, fmt.Sprintf("%s %s: states a %s of %d bytes, engine serves %d bytes",
				profile, s.command, what, got.bytes, want))
		}
	}
	return msgs
}

// checkMemoryFloor returns one message per command whose memoryCommands entry
// disagrees with the data: a listed command that states no total, or an
// unlisted command that states one.
func checkMemoryFloor(profile string, stated []statedMemory) []string {
	stating := map[string]bool{}
	for _, s := range stated {
		if len(s.totals) > 0 {
			stating[s.command] = true
		}
	}
	listed := map[string]bool{}
	var msgs []string
	for _, command := range memoryCommands[profile] {
		listed[command] = true
		if !stating[command] {
			msgs = append(msgs, profile+" "+command+": listed in memoryCommands but states no memory total")
		}
	}
	for command := range stating {
		if !listed[command] {
			msgs = append(msgs, profile+" "+command+": states a memory total but is not listed in memoryCommands")
		}
	}
	return msgs
}

func TestSSHMemoryTotalsMatchTheEngine(t *testing.T) {
	used := map[string]bool{}
	all := shippedSSHResources(t)
	for profile, resources := range all {
		want := GetDeviceProfile(profile).MemTotalKB
		stated := memoryStatements(profile, resources, sshMemorySkip, used)
		for _, s := range stated {
			for _, msg := range checkSSHMemory(profile, s, want) {
				t.Error(msg)
			}
		}
		for _, msg := range checkMemoryFloor(profile, stated) {
			t.Error(msg)
		}
	}
	for profile := range memoryCommands {
		if _, ok := all[profile]; !ok {
			t.Errorf("memoryCommands names %s, which ships no SSH resources", profile)
		}
	}
	for key, reason := range sshMemorySkip {
		if !used[key] {
			t.Errorf("skip entry %q (%s) matches no shipped line that needs a skip", key, reason)
		}
	}
}

func TestSSHMemoryParserRefusesUnknownFormat(t *testing.T) {
	for _, response := range []string{
		"Total memory: 12 parsecs",
		"Total memory: 12 parsecs (40% used)",
		"KiB Mem :   131072 total,    35840 free,    43008 used",
		"Total Memory: 16 GiB (62% used)",
		"MemTotal:       131072 MB",
		"Memory usage: 16401408K total",
		"Overall memory: 16 parsecs",
	} {
		if _, unrecognised := sshMemoryTotals("show version", response); len(unrecognised) == 0 {
			t.Errorf("parser recognised %q", response)
		}
		stated := memoryStatements("x.json", []SSHResource{{Command: "show version", Response: response}}, nil, map[string]bool{})
		if msgs := checkSSHMemory("x.json", stated[0], 1); len(msgs) == 0 {
			t.Errorf("agreement check passed %q", response)
		}
	}
}

func TestSSHMemoryParserExemptsReadingsWithoutASize(t *testing.T) {
	for _, line := range []string{
		"Overall system memory utilization: 78%",
		"Utilized Memory        : 69%",
		"Utilized Memory: 12 GB",
		"Memory: 92% (CRITICAL: Memory usage critical)",
		"  Memory: 52°C (Warning)",
		"        Memory                            : 28 %",
	} {
		if _, unrecognised := sshMemoryTotals("show version", line); len(unrecognised) != 0 {
			t.Errorf("parser refused %q", line)
		}
	}
}

func TestSSHMemorySkipMatchesTheWholeLine(t *testing.T) {
	const command = "show chassis fpc"
	const line = "  Memory: 4096 MB DDR3"
	// A skip key whose line needs no skip is not used.
	const needless = "Slot State  no digits"
	skip := map[string]string{
		"juniper_mx240|" + command + "|" + line:     "test",
		"juniper_mx240|" + command + "|" + needless: "test",
	}
	read := func(response string, used map[string]bool) statedMemory {
		return memoryStatements("juniper_mx240.json", []SSHResource{{Command: command, Response: response}}, skip, used)[0]
	}
	used := map[string]bool{}
	if s := read(line, used); len(s.totals)+len(s.unrecognised) != 0 || len(used) != 1 {
		t.Errorf("the exact line was not skipped: %+v, used %v", s, used)
	}
	for _, other := range []string{line + " (spare)", line + "\r"} {
		used = map[string]bool{}
		if s := read(other, used); len(s.totals)+len(s.unrecognised) != 1 || len(used) != 0 {
			t.Errorf("%q was skipped on a prefix match: %+v, used %v", other, s, used)
		}
	}
	used = map[string]bool{}
	read(needless, used)
	if len(used) != 0 {
		t.Errorf("a line that needs no skip marked a key used: %v", used)
	}
}

func TestSSHMemoryFloorFailsWhenAListedTotalIsGone(t *testing.T) {
	const total = "Total memory: 8097512 kB"
	listed := []SSHResource{{Command: "show version", Response: total}}
	unlisted := append(listed, SSHResource{Command: "show other", Response: total})
	cases := []struct {
		name      string
		resources []SSHResource
		skip      map[string]string
		want      int // messages
	}{
		{"intact profile", listed, nil, 0},
		{"removed total", []SSHResource{{Command: "show version", Response: "Arista DCS-7280R3"}}, nil, 1},
		{"unlisted command", unlisted, nil, 1},
		{"listed command whose only total is skipped", listed,
			map[string]string{"arista_7280r3|show version|" + total: "test"}, 1},
		{"unlisted command whose only total is skipped", unlisted,
			map[string]string{"arista_7280r3|show other|" + total: "test"}, 0},
	}
	for _, c := range cases {
		stated := memoryStatements("arista_7280r3.json", c.resources, c.skip, map[string]bool{})
		if msgs := checkMemoryFloor("arista_7280r3.json", stated); len(msgs) != c.want {
			t.Errorf("%s: want %d floor messages, got %v", c.name, c.want, msgs)
		}
	}
}
