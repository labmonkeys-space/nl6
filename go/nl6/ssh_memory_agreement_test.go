/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// freeHuman and topMiB read the total from the Mem: row of "free -h" (125Gi,
// 1.0Ti) and from top's "MiB Mem : 128000.0 total". freeCacheRow and topMemRow
// read the same two rows whole, for the buffers-and-cache breakdown: a row
// freeHuman reads must also match freeCacheRow, or the breakdown check fails.
var (
	freeHuman    = regexp.MustCompile(`^Mem:\s+([\d.]+)(Ki|Mi|Gi|Ti)\b`)
	freeCacheRow = regexp.MustCompile(`^Mem:(?:\s+[\d.]+(?:[KMGT]i|B)){4}\s+([\d.]+)(Ki|Mi|Gi|Ti|B)\b`)
	topMiB       = regexp.MustCompile(`^MiB Mem :\s*([\d.]+) total`)
	topMemRow    = regexp.MustCompile(`^MiB Mem :\s*([\d.]+) total,\s*([\d.]+) free,\s*([\d.]+) used,\s*([\d.]+) buff/cache`)
)

var freeUnit = map[string]float64{"B": 1, "Ki": bytesPerKB, "Mi": bytesPerMB, "Gi": bytesPerGB, "Ti": bytesPerTB}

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

// svmonMemoryRow and svmonWorkRow read svmon -G: the memory row's inuse and pin columns, and the
// pin and in use rows of the work/pers/clnt/other table, all in 4 KiB frames.
var (
	svmonMemoryRow = regexp.MustCompile(`^memory\s+\d+\s+(\d+)\s+\d+\s+(\d+)\s+\d+$`)
	svmonWorkRow   = regexp.MustCompile(`^(pin|in use)\s+(\d+)\s+(\d+)\s+(\d+)\s+(\d+)$`)
)

// checkSvmon returns one message per pin or in use row of an svmon -G
// response that does not sum to the memory row's pin or inuse column, and one
// per row of the three it cannot read. svmon prints the memory row first, so one
// pass sees it before the rows it checks. Any other command yields nothing.
func checkSvmon(profile, command, response string) []string {
	if command != "svmon -G" {
		return nil
	}
	var msgs []string
	var inuse, pin int64
	hasMemory := false
	checked := map[string]bool{}
	for _, line := range strings.Split(response, "\n") {
		if m := svmonMemoryRow.FindStringSubmatch(line); m != nil {
			inuse, _ = strconv.ParseInt(m[1], 10, 64)
			pin, _ = strconv.ParseInt(m[2], 10, 64)
			hasMemory = true
		}
		m := svmonWorkRow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		checked[m[1]] = true
		var sum int64
		for _, v := range m[2:] {
			n, _ := strconv.ParseInt(v, 10, 64)
			sum += n
		}
		want := pin
		if m[1] == "in use" {
			want = inuse
		}
		if sum != want {
			msgs = append(msgs, fmt.Sprintf("%s %s: %q row sums to %d, memory row says %d", profile, command, m[1], sum, want))
		}
	}
	if !hasMemory {
		msgs = append(msgs, profile+" "+command+": no memory row")
	}
	for _, row := range []string{"pin", "in use"} {
		if !checked[row] {
			msgs = append(msgs, fmt.Sprintf("%s %s: no %q row", profile, command, row))
		}
	}
	return msgs
}

var (
	meminfoRow = regexp.MustCompile(`^(Buffers|Cached|SReclaimable):\s+(\d+) kB$`)
	// vmstatHeader is the column row of procps vmstat; vmstatRow reads buff and
	// cache, in kB, from the data row under it.
	vmstatHeader = regexp.MustCompile(`^\s*r\s+b\s+swpd\s+free\s+buff\s+cache\b`)
	vmstatRow    = regexp.MustCompile(`^\s*\d+\s+\d+\s+\d+\s+\d+\s+(\d+)\s+(\d+)\s`)
)

// cacheReading is one buffers-and-cache figure the SSH text states, in kB.
// precisionKB is one unit in its last printed place; zero means exact.
type cacheReading struct {
	source      string
	kB          float64
	precisionKB float64
}

// checkMemoryBreakdowns returns one message per place where the text of one
// profile disagrees with itself: an svmon -G response that does not sum or
// lacks a row it must print, a top row that does not add up, a free -h Mem row
// with no buff/cache column, or two buffer/cache readings (top, free -h,
// /proc/meminfo, vmstat) that differ by more than the coarser one's printed
// precision.
func checkMemoryBreakdowns(profile string, resources []SSHResource) []string {
	var msgs []string
	var readings []cacheReading
	for _, r := range resources {
		msgs = append(msgs, checkSvmon(profile, r.Command, r.Response)...)
		var meminfoKB int64
		hasMeminfo, afterVmstatHeader := false, false
		for _, line := range strings.Split(r.Response, "\n") {
			if m := topMemRow.FindStringSubmatch(line); m != nil {
				total, _ := strconv.ParseFloat(m[1], 64)
				free, _ := strconv.ParseFloat(m[2], 64)
				used, _ := strconv.ParseFloat(m[3], 64)
				cache, _ := strconv.ParseFloat(m[4], 64)
				if d := free + used + cache - total; d > 0.1+1e-6 || d < -(0.1+1e-6) {
					msgs = append(msgs, fmt.Sprintf("%s %s: free+used+buff/cache is %.1f MiB, total says %.1f", profile, r.Command, free+used+cache, total))
				}
				// top prints one decimal in MiB.
				readings = append(readings, cacheReading{"top", cache * 1024, 0.1 * 1024})
			} else if topMiB.MatchString(line) {
				msgs = append(msgs, fmt.Sprintf("%s %s: top Mem row has no breakdown: %s", profile, r.Command, line))
			}
			if m := freeCacheRow.FindStringSubmatch(line); m != nil {
				unitKB := freeUnit[m[2]] / bytesPerKB
				v, _ := strconv.ParseFloat(m[1], 64)
				precision := unitKB
				if i := strings.IndexByte(m[1], '.'); i >= 0 {
					for range m[1][i+1:] {
						precision /= 10
					}
				}
				readings = append(readings, cacheReading{"free -h", v * unitKB, precision})
			} else if freeHuman.MatchString(line) {
				msgs = append(msgs, fmt.Sprintf("%s %s: Mem row has no buff/cache column: %s", profile, r.Command, line))
			}
			if m := meminfoRow.FindStringSubmatch(line); m != nil {
				n, _ := strconv.ParseInt(m[2], 10, 64)
				meminfoKB += n
				hasMeminfo = true
			}
			if vmstatHeader.MatchString(line) {
				afterVmstatHeader = true
				continue
			}
			// Only the first data row: later rows are later samples.
			if afterVmstatHeader {
				afterVmstatHeader = false
				if m := vmstatRow.FindStringSubmatch(line); m != nil {
					buff, _ := strconv.ParseInt(m[1], 10, 64)
					cache, _ := strconv.ParseInt(m[2], 10, 64)
					readings = append(readings, cacheReading{"vmstat", float64(buff + cache), 0})
				} else {
					msgs = append(msgs, fmt.Sprintf("%s %s: vmstat header has no data row: %s", profile, r.Command, line))
				}
			}
		}
		if afterVmstatHeader {
			msgs = append(msgs, fmt.Sprintf("%s %s: vmstat header has no data row", profile, r.Command))
		}
		if hasMeminfo {
			readings = append(readings, cacheReading{"/proc/meminfo Buffers+Cached+SReclaimable", float64(meminfoKB), 0})
		}
	}
	for i, a := range readings {
		for _, b := range readings[i+1:] {
			tolerance := max(a.precisionKB, b.precisionKB)
			if d := a.kB - b.kB; d > tolerance || d < -tolerance {
				msgs = append(msgs, fmt.Sprintf("%s: %s buff/cache is %.0f kB, %s says %.0f kB", profile, a.source, a.kB, b.source, b.kB))
			}
		}
	}
	return msgs
}

func TestSSHMemoryBreakdownsAgree(t *testing.T) {
	for profile, resources := range shippedSSHResources(t) {
		for _, msg := range checkMemoryBreakdowns(profile, resources) {
			t.Error(msg)
		}
	}
}

func TestSSHMemoryBreakdownsRefuseDisagreement(t *testing.T) {
	// Every reading below states 256 MiB of buffers and cache.
	const (
		svmon = "               size       inuse        free         pin     virtual\n" +
			"memory       1000         600         400         100         600\n" +
			"               work        pers        clnt       other\n"
		svmonPin   = "pin           40          30          20          10\n"
		svmonInUse = "in use       300         200          50          50\n"
		top        = "MiB Mem :   1024.0 total,    512.0 free,    256.0 used,    256.0 buff/cache"
		free       = "              total        used        free      shared  buff/cache   available\n" +
			"Mem:          1.0Gi       256Mi       512Mi       1.0Mi       256Mi       700Mi"
		meminfo = "MemTotal:        1048576 kB\nBuffers:           65536 kB\nCached:           196608 kB"
		vmstat  = "procs -----------memory---------- ---swap-- -----io---- -system-- ------cpu-----\n" +
			" r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st\n" +
			" 1  0      0 524288  65536 196608    0    0     0     0    1    1  1  1 98  0  0\n" +
			" 0  0      0 524288  65536 999999    0    0     0     0    1    1  1  1 98  0  0"
	)
	ssh := func(pairs ...string) []SSHResource {
		var out []SSHResource
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, SSHResource{Command: pairs[i], Response: pairs[i+1]})
		}
		return out
	}
	cases := []struct {
		name      string
		resources []SSHResource
		want      string // a substring of an expected message; empty for none
	}{
		{"all readings agree", ssh("svmon -G", svmon+svmonPin+svmonInUse, "top", top, "free -h", free,
			"meminfo", meminfo, "vmstat 1 3", vmstat), ""},
		{"SReclaimable counts", ssh("top", top, "meminfo",
			"Buffers:           65536 kB\nCached:           131072 kB\nSReclaimable:      65536 kB"), ""},
		{"svmon pin row off by one", ssh("svmon -G", svmon+"pin           40          30          20          11\n"+svmonInUse),
			`"pin" row sums to 101`},
		{"svmon in use row off by one", ssh("svmon -G", svmon+svmonPin+"in use       300         200          50          51\n"),
			`"in use" row sums to 601`},
		{"svmon pin row with a trailing space", ssh("svmon -G", svmon+"pin           40          30          20          11 \n"+svmonInUse),
			`no "pin" row`},
		{"svmon in use row labelled inuse", ssh("svmon -G", svmon+svmonPin+"inuse       300         200          50          51\n"),
			`no "in use" row`},
		{"svmon without a memory row", ssh("svmon -G", svmonPin+svmonInUse), "no memory row"},
		{"top row sums high", ssh("top", "MiB Mem :   1024.0 total,    513.0 free,    256.0 used,    256.0 buff/cache"),
			"free+used+buff/cache"},
		{"top row sums low", ssh("top", "MiB Mem :   1024.0 total,    511.0 free,    256.0 used,    256.0 buff/cache"),
			"free+used+buff/cache"},
		{"free -h off from top by more than one unit", ssh("top", top, "free -h",
			strings.Replace(free, "1.0Mi       256Mi", "1.0Mi       258Mi", 1)), "free -h"},
		{"free -h decimal within 0.1 unit of top", ssh("top", top, "free -h",
			strings.Replace(free, "1.0Mi       256Mi", "1.0Mi       0.3Gi", 1)), ""},
		{"free -h decimal off from top by more than 0.1 unit", ssh("top", top, "free -h",
			strings.Replace(free, "1.0Mi       256Mi", "1.0Mi       0.4Gi", 1)), "free -h"},
		{"free -h with a 0B column", ssh("top", top, "free -h",
			strings.Replace(free, "1.0Mi", "   0B", 1)), ""},
		// top prints one decimal in MiB, so it holds another reading to 0.1 MiB.
		{"meminfo within 0.1 MiB of top", ssh("top", top, "meminfo",
			strings.Replace(meminfo, "65536", "65636", 1)), ""},
		{"meminfo off from top by more than 0.1 MiB", ssh("top", top, "meminfo",
			strings.Replace(meminfo, "65536", "65640", 1)), "/proc/meminfo"},
		{"meminfo off from vmstat by 1 kB", ssh("vmstat 1 3", vmstat, "meminfo",
			strings.Replace(meminfo, "65536", "65537", 1)), "/proc/meminfo"},
		{"meminfo off from free -h, no top", ssh("free -h", free, "meminfo",
			strings.Replace(meminfo, "65536", "67584", 1)), "/proc/meminfo"},
		// meminfo agrees with top exactly, so only the free -h pair can name it.
		{"meminfo off from free -h, top present", ssh("top", top, "free -h",
			strings.Replace(free, "1.0Mi       256Mi", "1.0Mi       258Mi", 1), "meminfo", meminfo),
			"free -h buff/cache is 264192 kB, /proc/meminfo"},
		{"vmstat off from meminfo by 1 kB", ssh("meminfo", meminfo, "vmstat 1 3",
			strings.Replace(vmstat, "65536 196608", "65536 196609", 1)), "vmstat"},
		// Each neighbour pair agrees within free -h's 1 MiB; top and meminfo,
		// the first and the last, are 1000 kB apart.
		{"only the first and last readings disagree", ssh("top", top, "free -h", free, "meminfo",
			strings.Replace(meminfo, "65536", "66536", 1)), "top buff/cache is 262144 kB, /proc/meminfo"},
		{"free -h Mem row without a breakdown", ssh("free -h", "Mem:          1.0Gi       256Mi"),
			"no buff/cache column"},
		{"top Mem row without a breakdown", ssh("top", "MiB Mem :   1024.0 total,    512.0 free"),
			"top Mem row has no breakdown"},
		{"top row within exact 0.1 MiB at 65536 MiB", ssh("top", "MiB Mem :  65536.0 total,  32768.0 free,  16384.0 used,  16384.1 buff/cache"),
			""},
		{"vmstat header with malformed data row", ssh("vmstat 1 3",
			" r  b   swpd   free   buff  cache\nnot-a-vmstat-row"),
			"vmstat header has no data row"},
		{"vmstat header at end of response", ssh("vmstat 1 3",
			" r  b   swpd   free   buff  cache"),
			"vmstat header has no data row"},
	}
	for _, c := range cases {
		msgs := checkMemoryBreakdowns("x.json", c.resources)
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

// meminfoFileLRURow reads the /proc/meminfo rows the file LRU rule uses,
// in kB. Shmem is optional because head -20 cuts before it.
var meminfoFileLRURow = regexp.MustCompile(`^(Buffers|Cached|Active\(file\)|Inactive\(file\)|Shmem):\s+(\d+) kB$`)

// meminfoFileLRUProblem checks one /proc/meminfo response, in kB, against the
// kernel's file LRU rule. It returns "" when the response is fine, a message
// naming the missing rows when one is absent, and a message with the figures
// when the rule breaks.
//
// The kernel rule is Active(file) + Inactive(file) <= Buffers + Cached - Shmem.
// Buffers pages sit on the file LRU too. Shmem sits inside Cached but on the
// anon LRU. When Shmem is absent (as with head -20), Buffers + Cached is the
// tightest bound the text shows; when Shmem is present, it is subtracted.
func meminfoFileLRUProblem(response string) string {
	rows := map[string]int64{}
	for _, line := range strings.Split(response, "\n") {
		if m := meminfoFileLRURow.FindStringSubmatch(line); m != nil {
			rows[m[1]], _ = strconv.ParseInt(m[2], 10, 64)
		}
	}
	var missing []string
	for _, name := range []string{"Buffers", "Cached", "Active(file)", "Inactive(file)"} {
		if _, ok := rows[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return "no " + strings.Join(missing, ", ") + " row"
	}
	fileLRU := rows["Active(file)"] + rows["Inactive(file)"]
	shmem, hasShmem := rows["Shmem"]
	pageCache := rows["Buffers"] + rows["Cached"] - shmem
	if fileLRU > pageCache {
		if hasShmem {
			return fmt.Sprintf("Active(file) + Inactive(file) is %d kB, above Buffers + Cached - Shmem at %d kB", fileLRU, pageCache)
		}
		return fmt.Sprintf("Active(file) + Inactive(file) is %d kB, above Buffers + Cached at %d kB", fileLRU, pageCache)
	}
	return ""
}

func TestMeminfoFileLRUFitsInThePageCache(t *testing.T) {
	all := shippedSSHResources(t)
	checked := 0
	for _, profile := range slices.Sorted(maps.Keys(all)) {
		for _, r := range all[profile] {
			if !strings.Contains(r.Command, "/proc/meminfo") {
				continue
			}
			checked++
			if msg := meminfoFileLRUProblem(r.Response); msg != "" {
				t.Errorf("%s %s: %s", profile, r.Command, msg)
			}
		}
	}
	// A rename of the command must not turn this check into a no-op.
	if checked == 0 {
		t.Error("no shipped /proc/meminfo output found")
	}
}

func TestMeminfoFileLRURefusesOverflow(t *testing.T) {
	meminfo := func(buffers, cached, activeFile, inactiveFile string) string {
		return "MemTotal:       65536000 kB\n" +
			"Buffers:  " + buffers + " kB\n" +
			"Cached:  " + cached + " kB\n" +
			"Active(file):  " + activeFile + " kB\n" +
			"Inactive(file):  " + inactiveFile + " kB\n"
	}
	cases := []struct {
		name     string
		response string
		want     string // a substring of the expected message; empty for none
	}{
		{"file LRU well inside the page cache", meminfo("100", "1000", "300", "400"), ""},
		{"file LRU above Buffers plus Cached", meminfo("100", "1000", "700", "401"), "1101"},
		{"file LRU equal to Buffers plus Cached", meminfo("100", "1000", "700", "400"), ""},
		// Above Cached alone, within Buffers plus Cached: Buffers counts.
		{"file LRU above Cached but within Buffers plus Cached", meminfo("100", "1000", "700", "350"), ""},
		{"file LRU above Buffers plus Cached minus Shmem", meminfo("100", "1000", "700", "350") + "Shmem: 100 kB\n", "1000"},
		{"file LRU equal to Buffers plus Cached minus Shmem", meminfo("100", "1000", "700", "300") + "Shmem: 100 kB\n", ""},
		{"no Active(file) row", "Buffers: 100 kB\nCached: 1000 kB\nInactive(file): 1 kB\n", "Active(file)"},
		{"no Cached row", "Buffers: 100 kB\nActive(file): 1 kB\nInactive(file): 1 kB\n", "Cached"},
	}
	for _, c := range cases {
		got := meminfoFileLRUProblem(c.response)
		if c.want == "" && got != "" {
			t.Errorf("%s: want no message, got %q", c.name, got)
		}
		if c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: want a message containing %q, got %q", c.name, c.want, got)
		}
	}
}

// shippedSNMPValue returns the shipped response of oid in one profile.
func shippedSNMPValue(t *testing.T, profileDir, oid string) string {
	t.Helper()
	parts, _ := filepath.Glob("resources/" + profileDir + "/*snmp*.json")
	for _, part := range parts {
		raw, err := os.ReadFile(part)
		if err != nil {
			t.Fatal(err)
		}
		var p struct {
			SNMP []struct {
				OID      string `json:"oid"`
				Response any    `json:"response"`
			} `json:"snmp"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("%s: %v", part, err)
		}
		for _, e := range p.SNMP {
			if e.OID == oid {
				return fmt.Sprint(e.Response)
			}
		}
	}
	t.Fatalf("%s ships no %s", profileDir, oid)
	return ""
}
