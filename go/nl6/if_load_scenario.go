/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

// IfLoadScenario controls how much of its speed each interface of a device
// carries. It moves the octet dial, and every column derived from it; the
// error and flap scenarios are independent of it.
type IfLoadScenario string

const (
	IfLoadIdle      IfLoadScenario = "idle"      // 1 to 10 % of ifSpeed
	IfLoadTypical   IfLoadScenario = "typical"   // 10 to 40 %
	IfLoadBusy      IfLoadScenario = "busy"      // 40 to 70 %
	IfLoadSaturated IfLoadScenario = "saturated" // default; 60 to 100 %
)

// ParseIfLoadScenario canonicalises s (case-insensitive) to one of the four
// known scenarios. Empty input maps to IfLoadSaturated. Unknown values return
// an error naming the accepted scenarios, for the CLI and REST alike.
func ParseIfLoadScenario(s string) (IfLoadScenario, error) {
	switch l := IfLoadScenario(strings.ToLower(strings.TrimSpace(s))); l {
	case "":
		return IfLoadSaturated, nil
	case IfLoadIdle, IfLoadTypical, IfLoadBusy, IfLoadSaturated:
		return l, nil
	default:
		return "", fmt.Errorf("invalid if_load_scenario %q (accepted: idle, typical, busy, saturated)", s)
	}
}

// ifLoad is one interface's load dial, as fractions of its speed: the served
// rate is mean + swing·sin, the same in both directions but for the phase.
// swing stays below mean, so the octet integral always grows.
type ifLoad struct {
	mean, swing float64
}

// saturatedLoad is the one curve every interface of a saturated device runs.
var saturatedLoad = ifLoad{mean: 0.8, swing: 0.2}

// ifLoadSeedSalt separates the load dials from the stream the other interface
// dials are drawn from, so a scenario moves the load and nothing else.
const ifLoadSeedSalt = 0x4C4F_4144

// drawIfLoad draws one interface's dial inside the scenario's band. The swing
// is a tenth to a half of the band's width and the mean is placed so the whole
// sine fits, so every port moves and none leaves the band.
func drawIfLoad(rng *rand.Rand, s IfLoadScenario) ifLoad {
	var lo, hi float64
	switch s {
	case IfLoadIdle:
		lo, hi = 0.01, 0.10
	case IfLoadTypical:
		lo, hi = 0.10, 0.40
	case IfLoadBusy:
		lo, hi = 0.40, 0.70
	default: // IfLoadSaturated and any unknown value
		return saturatedLoad
	}
	swing := (hi - lo) * (0.1 + 0.4*rng.Float64())
	mean := lo + swing + rng.Float64()*(hi-lo-2*swing)
	return ifLoad{mean: mean, swing: swing}
}
