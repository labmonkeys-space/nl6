/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/json"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// loadBandsUnderTest restates the documented bands, so a changed band fails
// here instead of moving the test with it.
var loadBandsUnderTest = map[IfLoadScenario]struct{ lo, hi float64 }{
	IfLoadIdle:      {0.01, 0.10},
	IfLoadTypical:   {0.10, 0.40},
	IfLoadBusy:      {0.40, 0.70},
	IfLoadSaturated: {0.60, 1.00},
}

func newLoadCycler(t *testing.T, res *DeviceResources, seed int64, load IfLoadScenario) *IfCounterCycler {
	t.Helper()
	withIfScenario(t, IfScenarioAllNormal, 0)
	mc := NewMetricsCycler(0, GetDeviceProfile(""), newBootClock(time.Now()))
	mc.InitIfCountersWithLoad(res, seed, IfErrorTypical, load)
	ic := mc.ifCounters.Load()
	if ic == nil {
		t.Fatal("no cycler")
	}
	return ic
}

// hundredGigPorts returns resources with n standalone 100G interfaces.
func hundredGigPorts(t *testing.T, n int) *DeviceResources {
	t.Helper()
	speeds := make([]uint64, n)
	for i := range speeds {
		speeds[i] = 100_000_000_000
	}
	return buildTestResources(t, speeds)
}

// utilisations returns the served utilisation of one interface and direction
// over each minute of one dial period, from the HC octet column.
func utilisations(t *testing.T, ic *IfCounterCycler, column string, ifIndex int) []float64 {
	t.Helper()
	const step = 60.0
	speed := float64(ic.ifSpeedBps[ifIndex-1]) / 8
	var out []float64
	prev := col(t, ic, ifXTablePrefix+column, ifIndex, 0)
	for at := step; at <= hcPeriodSec; at += step {
		v := col(t, ic, ifXTablePrefix+column, ifIndex, at)
		if v <= prev {
			t.Fatalf("ifIndex %d column %s: %d at t=%g is not above %d", ifIndex, column, v, at, prev)
		}
		out = append(out, float64(v-prev)/step/speed)
		prev = v
	}
	return out
}

func TestParseIfLoadScenario(t *testing.T) {
	valid := map[string]IfLoadScenario{
		"":            IfLoadSaturated,
		"idle":        IfLoadIdle,
		"typical":     IfLoadTypical,
		"busy":        IfLoadBusy,
		"saturated":   IfLoadSaturated,
		" Saturated ": IfLoadSaturated,
		"IDLE":        IfLoadIdle,
	}
	for in, want := range valid {
		got, err := ParseIfLoadScenario(in)
		if err != nil || got != want {
			t.Errorf("ParseIfLoadScenario(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"banana", "clean", "degraded", "80", "full"} {
		_, err := ParseIfLoadScenario(bad)
		if err == nil {
			t.Errorf("ParseIfLoadScenario(%q) accepted", bad)
			continue
		}
		for _, name := range []string{"if_load_scenario", "idle", "typical", "busy", "saturated"} {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("ParseIfLoadScenario(%q) error %q does not name %q", bad, err, name)
			}
		}
	}
}

// Every interface stays inside its band over a whole dial period, in both
// directions, and strictly grows. A port also moves: the band is not a flat
// line per port.
func TestLoadScenarioKeepsEveryInterfaceInItsBand(t *testing.T) {
	for load, band := range loadBandsUnderTest {
		width := band.hi - band.lo
		for _, seed := range []int64{1, 42, -7} {
			ic := newLoadCycler(t, hundredGigPorts(t, 48), seed, load)
			for i := 1; i <= 48; i++ {
				for _, column := range []string{"6.", "10."} {
					u := utilisations(t, ic, column, i)
					lo, hi := slices.Min(u), slices.Max(u)
					if lo < band.lo-1e-6 || hi > band.hi+1e-6 {
						t.Errorf("%s seed %d ifIndex %d column %s: %.4f to %.4f, want inside %.2f to %.2f",
							load, seed, i, column, lo, hi, band.lo, band.hi)
					}
					// The narrowest swing is a tenth of the band each side of the mean.
					if hi-lo < 0.19*width {
						t.Errorf("%s seed %d ifIndex %d column %s: swings only %.4f of a %.2f band",
							load, seed, i, column, hi-lo, width)
					}
				}
			}
		}
	}
}

// Two ports of one device do not carry the same load, except under saturated,
// where every port runs the one 60 to 100 % curve.
func TestLoadScenarioGivesPortsDifferentLoads(t *testing.T) {
	hourlyMeans := func(load IfLoadScenario) []float64 {
		ic := newLoadCycler(t, hundredGigPorts(t, 48), 1, load)
		var means []float64
		for i := 1; i <= 48; i++ {
			grown := col(t, ic, ifXTablePrefix+"6.", i, hcPeriodSec) - col(t, ic, ifXTablePrefix+"6.", i, 0)
			means = append(means, float64(grown)*8/hcPeriodSec/1e11)
		}
		slices.Sort(means)
		return means
	}
	for _, load := range []IfLoadScenario{IfLoadIdle, IfLoadTypical, IfLoadBusy} {
		width := loadBandsUnderTest[load].hi - loadBandsUnderTest[load].lo
		means := hourlyMeans(load)
		if spread := means[47] - means[0]; spread < width/2 {
			t.Errorf("%s: hourly means spread over %.4f, want at least half of the %.2f band", load, spread, width)
		}
		for i := 1; i < len(means); i++ {
			if means[i]-means[i-1] < 1e-9 {
				t.Errorf("%s: two ports share the hourly mean %.9f", load, means[i])
			}
		}
	}
	means := hourlyMeans(IfLoadSaturated)
	if math.Abs(means[0]-0.8) > 1e-6 || math.Abs(means[47]-0.8) > 1e-6 {
		t.Errorf("saturated: hourly means %.6f to %.6f, want 0.8 on every port", means[0], means[47])
	}
}

// The load dials come from their own stream: the scenario moves no phase,
// packet size, mix or ppm, so a seed keeps the dials it always gave.
func TestLoadScenarioMovesNoOtherDial(t *testing.T) {
	ref := newLoadCycler(t, hundredGigPorts(t, 8), 5, IfLoadSaturated)
	for _, load := range []IfLoadScenario{IfLoadIdle, IfLoadTypical, IfLoadBusy} {
		ic := newLoadCycler(t, hundredGigPorts(t, 8), 5, load)
		for name, pair := range map[string][2][]float64{
			"phaseIn":       {ref.phaseIn, ic.phaseIn},
			"phaseOut":      {ref.phaseOut, ic.phaseOut},
			"pktSizeIn":     {ref.pktSizeIn, ic.pktSizeIn},
			"pktSizeOut":    {ref.pktSizeOut, ic.pktSizeOut},
			"ucastRatioIn":  {ref.ucastRatioIn, ic.ucastRatioIn},
			"bcastRatioOut": {ref.bcastRatioOut, ic.bcastRatioOut},
		} {
			if !slices.Equal(pair[0], pair[1]) {
				t.Errorf("%s: %s moved", load, name)
			}
		}
		if !slices.Equal(ref.errPpmIn, ic.errPpmIn) || !slices.Equal(ref.discPpmOut, ic.discPpmOut) {
			t.Errorf("%s: an error or discard ppm moved", load)
		}
	}
}

// The dials a device without a load scenario draws from its IP. The first and
// last of 48 ports pin every draw between them, because all ports share one
// stream: one more draw anywhere moves the last port. A device keeps its
// values from one release to the next only while these hold.
func TestDefaultKeepsTheDialsOfItsSeed(t *testing.T) {
	withIfScenario(t, IfScenarioAllNormal, 0)
	d := &DeviceSimulator{ID: "d", IP: net.ParseIP("10.42.0.3"), resources: hundredGigPorts(t, 48), resourceFile: "asr9k.json", IfErrorScenario: "typical"}
	initDeviceCyclers(d)
	ic := d.metricsCycler.ifCounters.Load()
	for _, want := range []struct {
		ifIndex           int
		baseIn, baseOut   uint64
		phaseIn, phaseOut float64
	}{
		{1, 885346921389103, 864348015443057, 1.092135204782815, 3.931774690798965},
		{48, 867234249598979, 895105534630439, 2.918242124581856, 5.109523504114693},
	} {
		s := want.ifIndex - 1
		if ic.baseInOctets[s] != want.baseIn || ic.baseOutOctets[s] != want.baseOut {
			t.Errorf("ifIndex %d: bases %d, %d; want %d, %d", want.ifIndex, ic.baseInOctets[s], ic.baseOutOctets[s], want.baseIn, want.baseOut)
		}
		if math.Abs(ic.phaseIn[s]-want.phaseIn) > 1e-12 || math.Abs(ic.phaseOut[s]-want.phaseOut) > 1e-12 {
			t.Errorf("ifIndex %d: phases %.15f, %.15f; want %.15f, %.15f", want.ifIndex, ic.phaseIn[s], ic.phaseOut[s], want.phaseIn, want.phaseOut)
		}
	}
}

// Ports differ in swing as well as in mean, and the load stream is not the
// stream of the other dials: reusing its seed would tie a port's load to its
// base jitter.
func TestLoadDialsHaveTheirOwnDraws(t *testing.T) {
	for _, load := range []IfLoadScenario{IfLoadIdle, IfLoadTypical, IfLoadBusy} {
		width := loadBandsUnderTest[load].hi - loadBandsUnderTest[load].lo
		ic := newLoadCycler(t, hundredGigPorts(t, 48), 1, load)
		lo, hi := math.Inf(1), 0.0
		for _, l := range ic.load {
			lo, hi = min(lo, l.swing), max(hi, l.swing)
		}
		if hi-lo < 0.2*width {
			t.Errorf("%s: swings run from %.4f to %.4f, want a spread of at least a fifth of the %.2f band", load, lo, hi, width)
		}
		day := 1e11 / 8 * ic.load[0].mean * 86400
		jitter := (float64(ic.baseInOctets[0]) - day) / (day * 0.05)
		if draw := (ic.load[0].swing/width - 0.1) / 0.4; math.Abs(draw-jitter) < 1e-6 {
			t.Errorf("%s: the first load draw %.9f is the first base jitter draw", load, draw)
		}
	}
}

// A device that names no load scenario serves exactly the saturated curve.
func TestDefaultLoadIsSaturated(t *testing.T) {
	res := hundredGigPorts(t, 8)
	mc := NewMetricsCycler(0, GetDeviceProfile(""), newBootClock(time.Now()))
	mc.InitIfCountersWithScenario(res, 5, IfErrorTypical)
	def := mc.ifCounters.Load()
	sat := newLoadCycler(t, res, 5, IfLoadSaturated)
	for i := 1; i <= 8; i++ {
		for _, c := range ifCyclerColumns {
			if isStateCol(c.col, c.prefix) {
				continue
			}
			oid := c.prefix + strconv.Itoa(c.col) + "." + strconv.Itoa(i)
			for _, at := range []float64{0, 777, 3600} {
				if a, b := def.GetDynamicAt(oid, at), sat.GetDynamicAt(oid, at); a != b {
					t.Errorf("%s at t=%g: default %s, saturated %s", oid, at, a, b)
				}
			}
		}
	}
}

// The base a device boots with is 24 h at the interface's own mean, plus up to
// 5 %, on the octet columns and through them on the packet columns.
func TestLoadScenarioSeedsTheBaseAtItsMean(t *testing.T) {
	for load := range loadBandsUnderTest {
		ic := newLoadCycler(t, hundredGigPorts(t, 48), 3, load)
		for i := 1; i <= 48; i++ {
			for _, d := range []struct {
				octets, ucast string
				size, ratio   float64
			}{
				{"6.", "7.", ic.pktSizeIn[i-1], ic.ucastRatioIn[i-1]},
				{"10.", "11.", ic.pktSizeOut[i-1], ic.ucastRatioOut[i-1]},
			} {
				base := col(t, ic, ifXTablePrefix+d.octets, i, 0)
				hour := col(t, ic, ifXTablePrefix+d.octets, i, hcPeriodSec) - base
				if days := float64(base) / (24 * float64(hour)); days < 0.999999 || days > 1.050001 {
					t.Errorf("%s ifIndex %d column %s: the base holds %.4f days at the served mean, want 1 to 1.05", load, i, d.octets, days)
				}
				want := float64(base) / d.size * d.ratio
				if got := float64(col(t, ic, ifXTablePrefix+d.ucast, i, 0)); math.Abs(got-want) > 2 {
					t.Errorf("%s ifIndex %d column %s: unicast base %.0f, want %.0f", load, i, d.ucast, got, want)
				}
			}
		}
	}
}

// Roll-up under a band: an aggregate is the sum of its members and children
// stay below their parent, on every shipped profile that has a hierarchy, and
// every interface that serves its own dial stays in the band.
func TestLoadScenarioRollsUpOnShippedProfiles(t *testing.T) {
	sm := &SimulatorManager{resourcesCache: make(map[string]*DeviceResources)}
	band := loadBandsUnderTest[IfLoadTypical]
	var standalone, children, aggregates int
	for _, profile := range shippedProfileNames(t) {
		res, err := sm.LoadSpecificResources(profile)
		if err != nil {
			t.Fatal(err)
		}
		withIfScenario(t, IfScenarioAllNormal, 0)
		mc := NewMetricsCycler(0, GetDeviceProfile(""), newBootClock(time.Now()))
		mc.InitIfCountersWithLoad(res, 1, IfErrorClean, IfLoadTypical)
		ic := mc.ifCounters.Load()
		if ic == nil {
			continue
		}
		for _, c := range []string{ifXTablePrefix + "6.", ifXTablePrefix + "10."} {
			grown := func(i int) uint64 { return col(t, ic, c, i, hcPeriodSec) - col(t, ic, c, i, 0) }
			below := map[int]uint64{}
			for _, i := range ic.sortedIfIndexes {
				p := ic.counterParent[i-1]
				switch {
				case ic.members[i-1] != nil:
					aggregates++
					var sum uint64
					for _, m := range ic.members[i-1] {
						sum += grown(m)
					}
					if got := grown(i); got != sum {
						t.Errorf("%s %s%d: aggregate grew %d, members %d", profile, c, i, got, sum)
					}
				case p != 0:
					children++
					below[p] += grown(i)
				case ic.state.OperStatus(i) == OperUp && ic.ifSpeedBps[i-1] > 0:
					standalone++
					u := float64(grown(i)) * 8 / hcPeriodSec / float64(ic.ifSpeedBps[i-1])
					if u < band.lo || u > band.hi {
						t.Errorf("%s %s%d: hourly mean %.4f outside %.2f to %.2f", profile, c, i, u, band.lo, band.hi)
					}
				}
			}
			for p, sum := range below {
				if got := grown(p); sum > got {
					t.Errorf("%s %s%d: children grew %d, parent %d", profile, c, p, sum, got)
				}
			}
		}
	}
	if standalone == 0 || children == 0 || aggregates == 0 {
		t.Fatalf("checked %d standalone, %d children, %d aggregates; each must be above 0", standalone, children, aggregates)
	}
}

// The scenario reaches the cycler through the seed and initDeviceCyclers, the
// two steps both creation paths share, and depends on the device IP alone.
func TestLoadScenarioReachesTheDevice(t *testing.T) {
	withIfScenario(t, IfScenarioAllNormal, 0)
	build := func(ip string, seed *ExportSeed) *DeviceSimulator {
		d := &DeviceSimulator{ID: "device-" + ip, IP: net.ParseIP(ip), resources: hundredGigPorts(t, 4), resourceFile: "asr9k.json"}
		applyExportSeed(d, seed)
		initDeviceCyclers(d)
		return d
	}
	means := func(d *DeviceSimulator) (out []float64) {
		for _, l := range d.metricsCycler.ifCounters.Load().load {
			out = append(out, l.mean)
		}
		return out
	}
	busy := build("10.42.0.3", &ExportSeed{IfLoadScenario: IfLoadBusy})
	if busy.IfLoadScenario != "busy" {
		t.Errorf("IfLoadScenario = %q, want busy", busy.IfLoadScenario)
	}
	for _, m := range means(busy) {
		if m <= 0.40 || m >= 0.70 {
			t.Errorf("busy device draws a mean of %.4f", m)
		}
	}
	if again := build("10.42.0.3", &ExportSeed{IfLoadScenario: IfLoadBusy}); !slices.Equal(means(busy), means(again)) {
		t.Error("one IP drew two sets of loads")
	}
	if other := build("10.42.0.4", &ExportSeed{IfLoadScenario: IfLoadBusy}); slices.Equal(means(busy), means(other)) {
		t.Error("two IPs drew the same loads")
	}
	for name, seed := range map[string]*ExportSeed{"nil seed": nil, "empty seed": {}} {
		d := build("10.42.0.3", seed)
		if d.IfLoadScenario != "saturated" {
			t.Errorf("%s: IfLoadScenario = %q, want saturated", name, d.IfLoadScenario)
		}
	}
}

// GET /api/v1/devices reports the band, and omits it on the default as it does
// for the other scenarios.
func TestListDevicesEchoesTheLoadScenario(t *testing.T) {
	for scenario, want := range map[string]string{"": "", "saturated": "", "idle": "idle", "typical": "typical", "busy": "busy"} {
		d := &DeviceSimulator{ID: "d", IP: net.ParseIP("10.42.0.3"), resourceFile: "asr9k.json", IfLoadScenario: scenario}
		sm := &SimulatorManager{devices: map[string]*DeviceSimulator{"d": d}}
		list := sm.ListDevices()
		if len(list) != 1 {
			t.Fatalf("%d devices listed, want 1", len(list))
		}
		raw, err := json.Marshal(list[0])
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		v, present := got["if_load_scenario"]
		if present != (want != "") || (present && v != want) {
			t.Errorf("scenario %q: if_load_scenario = %v (present %t), want %q", scenario, v, present, want)
		}
	}
}
