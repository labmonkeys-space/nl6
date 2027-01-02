/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	walkProfileGoldenDir = "../cmd/walk-profile/testdata/synthetic.golden/example_router"
	walkProfileReport    = "../cmd/walk-profile/testdata/synthetic.golden/report.txt"
	walkProfileWalkPath  = "../cmd/walk-profile/testdata/synthetic/example_router/walk.jsonl"
)

type walkProfileRow struct {
	OID  string `json:"oid"`
	Type string `json:"type"`
}

func readWalkProfileRows(t *testing.T) []walkProfileRow {
	t.Helper()
	f, err := os.Open(walkProfileWalkPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows []walkProfileRow
	for dec := json.NewDecoder(f); ; {
		var row walkProfileRow
		if err := dec.Decode(&row); errors.Is(err, io.EOF) {
			return rows
		} else if err != nil {
			t.Fatalf("%s: %v", walkProfileWalkPath, err)
		}
		rows = append(rows, row)
	}
}

// walkProfileTypesFor returns the types of the walk rows that share the most
// leading arcs with oid. Rendering changes the index of a row and never its
// column, so for a rendered row these are rows of its own column.
func walkProfileTypesFor(oid string, walk []walkProfileRow) []string {
	arcs, most := strings.Split(oid, "."), 0
	types := map[string]bool{}
	for _, row := range walk {
		n := 0
		for i, arc := range strings.Split(row.OID, ".") {
			if i == len(arcs) || arcs[i] != arc {
				break
			}
			n++
		}
		if n > most {
			most = n
			clear(types)
		}
		if n == most {
			types[row.Type] = true
		}
	}
	return slices.Sorted(maps.Keys(types))
}

// walkProfileAnsweredOtherwise is the rows of the golden part nl6 does not answer
// as written: what it answers after an hour of uptime, and the note the report
// needs, as the name before the value of the row and the text after it.
var walkProfileAnsweredOtherwise = map[string]struct{ answer, name, note string }{
	ifTablePrefix + "8.2": {"2", "ifOperStatus.2 of the profile", `nl6 answers "2", because ifAdminStatus.2 is "2"`},
	hrSystemUptimeOID:     {"360000", "hrSystemUptime.0", "nl6 answers the uptime of the simulated device"},
}

// checkWalkProfileValues compares what a GET and a walk answer with every row of
// the part, except the ifHCInOctets keys, whose value nl6 never serves.
func checkWalkProfileValues(t *testing.T, server *SNMPServer, report string) {
	t.Helper()
	rows := server.device.resources.SNMP
	walked := map[string]string{}
	for oid := ".1"; ; {
		next, value := server.findNextOID(oid)
		if next == "" || value == valueEndOfMibView {
			break
		}
		walked[next], oid = value, next
	}
	unused := maps.Clone(walkProfileAnsweredOtherwise)
	for _, r := range rows {
		if strings.HasPrefix(r.OID, ifXTablePrefix+"6.") {
			continue
		}
		want := r.Response
		if other, ok := walkProfileAnsweredOtherwise[r.OID]; ok {
			delete(unused, r.OID)
			want = other.answer
			if want == r.Response {
				t.Errorf("%s = %q is answered as written, so it is no exception", r.OID, want)
			}
			if note := fmt.Sprintf("\nnote\t%s is %q and %s\n", other.name, r.Response, other.note); !strings.Contains(report, note) {
				t.Errorf("%s is not answered as written, and %s has no line %q", r.OID, walkProfileReport, note)
			}
		}
		value, reached := walked[r.OID]
		if !reached {
			t.Errorf("a walk does not reach %s", r.OID)
		}
		for how, got := range map[string]string{"GET": server.findResponse(r.OID), "walk": value} {
			if got != want {
				t.Errorf("%s answers %s = %q, want %q (the part has %q)", how, r.OID, got, want, r.Response)
			}
		}
	}
	for oid := range unused {
		t.Errorf("%s is an exception and has no row", oid)
	}
}

// TestWalkProfileSyntheticLoadsClean holds what walk-profile renders to nl6
// itself. The tool embeds a copy of nl6's rules, and this is where the loader,
// the encoder, the interface engine and the lookups judge its output.
func TestWalkProfileSyntheticLoadsClean(t *testing.T) {
	walk := readWalkProfileRows(t)
	parts, err := filepath.Glob(filepath.Join(walkProfileGoldenDir, "*.json"))
	if err != nil || len(parts) == 0 {
		t.Fatalf("no part in %s: %v", walkProfileGoldenDir, err)
	}
	contents := map[string]string{}
	for _, path := range parts {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		contents[filepath.Base(path)] = string(b)
	}
	report, err := os.ReadFile(walkProfileReport)
	if err != nil {
		t.Fatal(err)
	}

	t.Chdir(t.TempDir())
	for name, content := range contents {
		writeResourceFile(t, filepath.Join("resources", "example_router", name), content)
	}
	server := deviceForProfile(t, "example_router.json") // fails when the load does
	device := server.device
	// An hour of uptime, which is not what the walk has.
	device.boot = newBootClock(time.Unix(0, 0))
	device.now = func() time.Time { return device.boot.Instant().Add(time.Hour) }

	wireNames := maps.Clone(walkProfileWireNames)
	wireNames[ASN1_INTEGER] = "INTEGER"
	for _, r := range device.resources.SNMP {
		if slices.Contains(liveSystemOIDs[:], r.OID) || isLLDPOID(r.OID) {
			t.Errorf("%s is served live by nl6, so its row is dead data", r.OID)
		}
		sent := encodeTypedValue(r.OID, r.Response)[0]
		if sent == ASN1_INTEGER {
			if _, err := strconv.ParseInt(r.Response, 10, 32); err != nil {
				t.Errorf("%s = %s goes out as an INTEGER and does not fit Integer32", r.OID, r.Response)
			}
		}
		if types := walkProfileTypesFor(r.OID, walk); !slices.Equal(types, []string{wireNames[sent]}) {
			t.Errorf("%s = %q goes out with tag 0x%02X (%s), and the walk has %q for the object",
				r.OID, r.Response, sent, wireNames[sent], types)
		}
	}

	// nl6 takes its interfaces from the ifHCInOctets keys.
	described := profileIfIndexes(t, device.resources)
	counted := device.metricsCycler.ifCounters.Load().SortedIfIndices()
	if len(described) == 0 || !slices.Equal(described, counted) {
		t.Errorf("ifDescr has the interfaces %v and ifHCInOctets %v", described, counted)
	}
	if !device.servesHrSystemUptime() {
		t.Errorf("%s is not in the index, so nl6 does not serve it", hrSystemUptimeOID)
	}
	checkWalkProfileValues(t, server, string(report))
}
