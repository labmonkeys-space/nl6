/*
 * © 2025 Sharon Aicler (saichler@gmail.com)
 *
 * Layer 8 Ecosystem is licensed under the Apache License, Version 2.0.
 * You may obtain a copy of the License at:
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"strconv"
	"strings"
	"time"
)

// findResponse answers one GET binding from the reading served now. A request
// with several bindings reads once and calls findResponseAt.
func (s *SNMPServer) findResponse(oid string) string {
	return s.findResponseAt(oid, s.takeReading())
}

// requestReading is what one request reads once and serves every binding
// from: the metric point (nl6#975) and the uptime (nl6#1087). Read per
// binding, a GET of sysUpTime.0 and hrSystemUptime.0 could straddle a tick and
// answer two values for one instant. The zero value is a device with no boot
// instant, which answers both uptimes from its rows.
type requestReading struct {
	point  int
	booted bool   // the device has a boot instant, so the uptimes are live
	ticks  uint32 // the uptime at the request's instant, when booted
}

// uptime is the live sysUpTime.0 value. It is formatted only where an uptime
// is served, so a request that asks for none allocates nothing for it.
func (r requestReading) uptime() string {
	return strconv.FormatUint(uint64(r.ticks), 10)
}

// takeReading returns the reading served now. It reads the device clock once,
// so the metric point and the uptime of a request are read at one instant. A
// device without a cycler serves no metric OID, so its point of 0 is never
// used to index anything. A device with no boot instant has no live uptime,
// and its metric point still follows the clock from the cycler's own origin.
func (s *SNMPServer) takeReading() requestReading {
	d := s.device
	now := time.Now
	if d.now != nil {
		now = d.now
	}
	at := now()

	var r requestReading
	if mc := d.metricsCycler; mc != nil {
		r.point = mc.pointAt(at)
	}
	if !d.bootTime.IsZero() {
		r.booted = true
		r.ticks = uptimeTicks(d.bootTime, at)
	}
	return r
}

// findResponseAt is findResponse with the reading supplied by the request.
func (s *SNMPServer) findResponseAt(oid string, at requestReading) string {
	// sysUpTime.0 counts from the device's boot instant (nl6#1031), and so does
	// hrSystemUptime.0 where the profile carries its row (nl6#1087). A device
	// without one (hand-built test fixtures) falls through to its resources.
	if at.booted {
		if oid == sysUpTimeOID || (oid == hrSystemUptimeOID && s.device.servesHrSystemUptime()) {
			return at.uptime()
		}
	}

	// Handle dynamic sysLocation OID - lock-free access
	if oid == sysLocationOID {
		if val := s.device.cachedSysLocation.Load(); val != nil {
			return val.(string)
		}
		return s.device.sysLocation // Fallback
	}

	// Handle dynamic sysName OID - lock-free access
	if oid == sysNameOID {
		if val := s.device.cachedSysName.Load(); val != nil {
			return val.(string)
		}
		return s.device.sysName // Fallback
	}

	// Handle dynamic CPU/memory metric OIDs - per-device cycling values
	if s.device.metricsCycler != nil {
		if val := s.getMetricValue(oid, at.point); val != "" {
			return val
		}
		// Handle all dynamic IF-MIB counter OIDs (ifTable + ifXTable):
		// octets, HC packets, Counter32 shadows, error / discard. The
		// cycler returns "" for OIDs it doesn't own — fall through to
		// the static oidIndex lookup in that case.
		if ic := s.device.metricsCycler.ifCounters.Load(); ic != nil {
			if val := ic.GetDynamic(oid); val != "" {
				return val
			}
		}
	}

	// No interface-state scenario override here, deliberately (nl6#692).
	// `-if-scenario` shapes the state engine's SEED (scenarioSeed, called from
	// InitIfCountersWithScenario); the engine is then the single source every
	// reader agrees on. A read-time override used to sit at this point and was
	// dead code on every engine-backed device, because the cycler above serves
	// ifAdminStatus / ifOperStatus / ifLastChange from the engine and runs
	// first. Re-adding one would also shadow an SNMP SET or REST POST, which is
	// the defect nl6#692 was filed for.

	// LLDP-MIB neighbor / local-system tables and the ifAlias link label
	// are served by the topology-driven dynamic provider. Checked before
	// the static oidIndex so the dynamic ifAlias wins over any static .18
	// entry shipped in the device resources.
	if isLLDPOID(oid) || isIfAliasOID(oid) {
		if val := s.lldpGet(oid); val != "" {
			return val
		}
	}

	// Fast O(1) lookup using lock-free sync.Map
	if s.device.resources.oidIndex != nil {
		if response, exists := s.device.resources.oidIndex.Load(oid); exists {
			return response.(string)
		}
	}
	// Not in this device's MIB view. RFC 3416 §4.2.1 requires a noSuchObject
	// exception, not a value — answering with an octet string makes an
	// unimplemented OID look like data, and a collector typing the OID per its
	// MIB fails to convert it (nl6#517).
	return valueNoSuchObject
}

// Compare two OIDs lexicographically
// compareOIDs compares two dotted OIDs numerically, segment by segment,
// without allocating. It is on the GETBULK walk hot path (binary search, the
// LLDP sort comparator, and the lldpNextFromServed scan), so the previous
// strings.Split + strconv.Atoi implementation dominated CPU during fabric-wide
// Enlinkd walks. Semantics are identical to that implementation: a single
// leading "." is ignored; a missing segment counts as 0 for value comparison
// but a longer OID with an otherwise-equal prefix sorts after a shorter one; a
// non-numeric or empty segment parses as 0. Equivalence is pinned by a
// differential fuzz test against the reference in compareoids_test.go.
//
// Equivalence holds for every value SNMP can emit: sub-identifiers are 32-bit,
// so each segment fits well within int. A pathological segment of >18 digits
// would wrap in the accumulator below (the old strconv.Atoi clamped to MaxInt),
// but such an OID is malformed and never produced by a real agent or walk; the
// only consequence would be cosmetic mis-ordering, never a panic.
//
// A segment with a leading sign is a second exception. strconv.Atoi read "+5"
// as 5 and this function reads it as 0. The fuzz inputs carry no signed
// segment, and no OID that reaches this function does either: a request OID
// is decoded from BER, and the load refuses a resource key the encoder does
// not serve as written, which a signed arc is not.
func compareOIDs(oid1, oid2 string) int {
	c1 := newOIDCursor(oid1)
	c2 := newOIDCursor(oid2)
	for {
		v1, ok1 := c1.next()
		v2, ok2 := c2.next()
		if !ok1 && !ok2 {
			return 0
		}
		if v1 != v2 {
			if v1 < v2 {
				return -1
			}
			return 1
		}
		// Values equal (a missing segment yields 0); if one OID has run out
		// the shorter one sorts first. Any later non-zero segment on the
		// longer side would point the same direction, so deciding here is safe.
		if ok1 != ok2 {
			if !ok1 {
				return -1
			}
			return 1
		}
	}
}

// oidCursor yields the numeric value of successive OID segments without
// allocating. It mirrors strings.Split semantics exactly, including trailing
// empty segments (e.g. "1." yields {1, 0}).
type oidCursor struct {
	s    string
	i    int
	done bool
}

func newOIDCursor(oid string) oidCursor {
	// Drop a single leading dot (matches strings.TrimPrefix(oid, ".")).
	if len(oid) > 0 && oid[0] == '.' {
		oid = oid[1:]
	}
	// An empty (trimmed) OID has zero segments.
	return oidCursor{s: oid, done: oid == ""}
}

// next returns the value of the next segment and whether a segment was present.
// Exhausted cursors return (0, false), so missing segments compare as 0.
func (c *oidCursor) next() (int, bool) {
	if c.done {
		return 0, false
	}
	val := 0
	numeric := true
	start := c.i
	for c.i < len(c.s) && c.s[c.i] != '.' {
		ch := c.s[c.i]
		if ch >= '0' && ch <= '9' {
			val = val*10 + int(ch-'0')
		} else {
			numeric = false
		}
		c.i++
	}
	if !numeric || c.i == start {
		val = 0 // strconv.Atoi failure (non-digit) or empty segment → 0
	}
	if c.i < len(c.s) {
		c.i++ // consume the '.'; another segment follows (possibly empty)
	} else {
		c.done = true
	}
	return val, true
}

// Find the next OID in lexicographic order for SNMP GetNext requests.
// Builds the LLDP served-OID set for this single lookup. GETBULK callers
// that issue many lookups per request should instead build the set once and
// call findNextOIDWithServed to avoid rebuilding it per repetition.
func (s *SNMPServer) findNextOID(currentOID string) (string, string) {
	return s.findNextOIDWithServed(currentOID, s.lldpServedOIDs(), s.takeReading())
}

// findNextOIDWithServed is findNextOID with the LLDP served-OID set supplied
// by the caller. The set is a sorted (oid,value) snapshot; passing it lets a
// multi-repetition GETBULK reuse one snapshot across every repetition instead
// of recomputing the device's entire LLDP/ifAlias view on each walk step —
// the original hot path that turned a fabric-wide Enlinkd walk into O(steps ×
// links). nil/empty is valid (device serves no LLDP).
//
// The reading is supplied the same way, so a walk that crosses several metric
// OIDs within one GETNEXT or GETBULK serves them all from one point (nl6#975),
// and both uptimes from one instant (nl6#1087).
//
// A successor that does not advance past currentOID is answered as end of MIB
// and logged once per device. Every GETNEXT and GETBULK path of every version
// calls this function, so the check here covers them all (nl6#1090). Before it,
// only the v3 GETBULK loop and the v1 Counter64 skip loop had one, and a
// resource profile that mapped an OID to itself made every other path answer
// that OID forever. buildResourceIndexes no longer builds such a map; this is
// the bound if a future index defect does.
func (s *SNMPServer) findNextOIDWithServed(currentOID string, lldpServed []kvOID, at requestReading) (string, string) {
	nextOID, response := s.findNextCandidate(currentOID, lldpServed, at)
	if nextOID != "" && compareOIDs(nextOID, currentOID) <= 0 {
		s.logFirstNonAdvance(nextOID, currentOID)
		return "", valueEndOfMibView
	}
	return nextOID, response
}

// findNextCandidate is findNextOIDWithServed without the non-advance check.
// Call findNextOIDWithServed instead.
func (s *SNMPServer) findNextCandidate(currentOID string, lldpServed []kvOID, at requestReading) (string, string) {
	// Try pre-computed next OID map first (O(1) lookup)
	var precomputedNextOID string
	var precomputedNextResp string
	if s.device.resources.oidNextMap != nil {
		if nextOID, exists := s.device.resources.oidNextMap.Load(currentOID); exists {
			if response, exists := s.device.resources.oidIndex.Load(nextOID); exists {
				precomputedNextOID = nextOID.(string)
				precomputedNextResp = response.(string)
			}
		}
	}

	// Resolve dynamic sources up front so both fast-path and slow-path
	// candidate assembly can see them.
	sortedMetricOIDs := GetSortedMetricOIDs(s.device.resourceFile)
	var ifCycler *IfCounterCycler
	if s.device.metricsCycler != nil {
		ifCycler = s.device.metricsCycler.ifCounters.Load()
	}
	ifCyclerHasRows := ifCycler != nil && len(ifCycler.sortedIfIndexes) > 0

	// Resolve the next LLDP / ifAlias OID up front. The LLDP provider owns
	// two disjoint ranges (the 1.0.8802 subtree, which sorts BEFORE every
	// static OID, and ifXTable .18, which sorts mid-ifXTable), so a single
	// first/last bracket cannot describe it — lldpNextFromServed does the work
	// and the fast-path clearance below is derived from its result.
	lldpNextLLDP, lldpNextVal := lldpNextFromServed(lldpServed, currentOID)
	lldpHas := lldpNextLLDP != ""

	// sysUpTime.0 is live on a device with a boot instant, at the request's
	// reading.
	upLive := at.booted

	// Fast path: precomputedNextOID is safe to return immediately iff no
	// dynamic source can emit a candidate in (currentOID, precomputedNextOID].
	// For each source that condition is: source is empty, OR its first
	// owned OID is at/after precomputedNextOID, OR currentOID is at/after
	// its last owned OID.
	if precomputedNextOID != "" {
		// Strictly before the first metric OID: a static row ON a metric OID
		// goes to the slow path, where the metric value wins the tie (nl6#1056).
		metricsClear := len(sortedMetricOIDs) == 0 ||
			compareOIDs(precomputedNextOID, sortedMetricOIDs[0]) < 0 ||
			compareOIDs(currentOID, sortedMetricOIDs[len(sortedMetricOIDs)-1]) >= 0
		ifCyclerClear := !ifCyclerHasRows ||
			compareOIDs(precomputedNextOID, ifCycler.firstDynOID) <= 0 ||
			compareOIDs(currentOID, ifCycler.lastDynOID) >= 0
		// LLDP is clear iff it has no candidate at or before precomputedNextOID.
		// Without this term the static next is returned and the 1.0.8802
		// subtree (which sorts before all statics) is silently skipped.
		lldpClear := !lldpHas || compareOIDs(lldpNextLLDP, precomputedNextOID) > 0
		// The live system objects are clear unless the precomputed successor
		// steps over one. buildResourceIndexes leaves sysName.0 and
		// sysLocation.0 out of sortedOIDs, so without this term the successor
		// of sysContact.0 was sysServices.0 and a walk skipped both (nl6#1031);
		// a live sysUpTime.0 is the third. The predecessors are precomputed, so
		// this is a string comparison, not an OID comparison per walk step.
		systemClear := !stepsOverLiveSystemOID(currentOID, s.device.resources.systemGapPreds)
		if metricsClear && ifCyclerClear && lldpClear && systemClear {
			val := s.overrideIfHC(ifCycler, precomputedNextOID, precomputedNextResp)
			val = s.overrideHrSystemUptime(precomputedNextOID, val, at)
			return precomputedNextOID, s.overrideLLDP(precomputedNextOID, val)
		}
	}

	// Slow path: need to consider dynamic metric OIDs as candidates.
	// Dynamic OIDs (sysName.0, sysLocation.0) - check these with lock-free access

	var nextOID string
	var response string

	// Get cached dynamic values (lock-free)
	var cachedSysName, cachedSysLocation string
	if val := s.device.cachedSysName.Load(); val != nil {
		cachedSysName = val.(string)
	} else {
		cachedSysName = s.device.sysName
	}
	if val := s.device.cachedSysLocation.Load(); val != nil {
		cachedSysLocation = val.(string)
	} else {
		cachedSysLocation = s.device.sysLocation
	}

	// Use binary search on pre-sorted OIDs for O(log n) performance
	sortedOIDs := s.device.resources.sortedOIDs
	if len(sortedOIDs) == 0 {
		// Fallback to checking only dynamic OIDs (sysName/sysLocation + LLDP).
		best, bestVal := "", ""
		consider := func(o, v string) {
			if compareOIDs(o, currentOID) > 0 && (best == "" || compareOIDs(o, best) < 0) {
				best, bestVal = o, v
			}
		}
		if upLive {
			consider(sysUpTimeOID, "") // formatted below, only when it is served
		}
		consider(sysNameOID, cachedSysName)
		consider(sysLocationOID, cachedSysLocation)
		if lldpHas {
			consider(lldpNextLLDP, lldpNextVal)
		}
		if best == "" {
			return "", valueEndOfMibView
		}
		if upLive && best == sysUpTimeOID {
			bestVal = at.uptime()
		}
		return best, s.overrideLLDP(best, bestVal)
	}

	// Find first OID greater than currentOID using binary search
	left, right := 0, len(sortedOIDs)
	for left < right {
		mid := (left + right) / 2
		if compareOIDs(sortedOIDs[mid], currentOID) <= 0 {
			left = mid + 1
		} else {
			right = mid
		}
	}

	// Check candidates: next static OID, dynamic sysName/sysLocation, and metric OIDs
	candidates := make([]struct{ oid, resp string }, 0, 8)

	// Add pre-computed next static OID if available
	if precomputedNextOID != "" {
		candidates = append(candidates, struct{ oid, resp string }{
			oid:  precomputedNextOID,
			resp: precomputedNextResp,
		})
	} else if left < len(sortedOIDs) {
		// Fallback to binary search result
		staticOID := sortedOIDs[left]
		// Skip dynamic OIDs that might be in the sorted list
		if staticOID != sysNameOID && staticOID != sysLocationOID {
			if respVal, exists := s.device.resources.oidIndex.Load(staticOID); exists {
				candidates = append(candidates, struct{ oid, resp string }{
					oid:  staticOID,
					resp: respVal.(string),
				})
			}
		}
	}

	// Add dynamic OIDs if they're greater than currentOID
	if upLive && compareOIDs(sysUpTimeOID, currentOID) > 0 {
		// No value here: most steps that consider this candidate serve another
		// OID. The tie override below formats the uptime when it wins.
		candidates = append(candidates, struct{ oid, resp string }{oid: sysUpTimeOID})
	}
	if compareOIDs(sysNameOID, currentOID) > 0 {
		candidates = append(candidates, struct{ oid, resp string }{
			oid:  sysNameOID,
			resp: cachedSysName,
		})
	}
	if compareOIDs(sysLocationOID, currentOID) > 0 {
		candidates = append(candidates, struct{ oid, resp string }{
			oid:  sysLocationOID,
			resp: cachedSysLocation,
		})
	}

	// Add dynamic metric OIDs as candidates for walks (uses cached sorted slice)
	metricOID, metricVal := "", ""
	if s.device.metricsCycler != nil && len(sortedMetricOIDs) > 0 {
		for _, mOID := range sortedMetricOIDs {
			if compareOIDs(mOID, currentOID) > 0 {
				val := s.getMetricValue(mOID, at.point)
				if val != "" {
					candidates = append(candidates, struct{ oid, resp string }{
						oid:  mOID,
						resp: val,
					})
					metricOID, metricVal = mOID, val
					break // Only need the first (smallest) metric OID greater than current
				}
			}
		}
	}

	// Add the next dynamic ifTable/ifXTable counter row as a candidate.
	// Columns served analytically by IfCounterCycler (e.g.
	// ifHCInMulticastPkts) frequently have no static-JSON instance rows,
	// so without this a walk would skip the whole column even though GET
	// on a specific instance works.
	if ifCyclerHasRows {
		if nextOID, val := ifCycler.NextDynamicOID(currentOID); nextOID != "" {
			candidates = append(candidates, struct{ oid, resp string }{
				oid:  nextOID,
				resp: val,
			})
		}
	}

	// Add the next LLDP / ifAlias OID as a candidate. The 1.0.8802 rows
	// have no static-JSON instance, and a linked port's ifAlias may be
	// dynamic-only, so without this a walk would skip them.
	if lldpHas {
		candidates = append(candidates, struct{ oid, resp string }{
			oid:  lldpNextLLDP,
			resp: lldpNextVal,
		})
	}

	if len(candidates) == 0 {
		return "", valueEndOfMibView
	}

	// Find lexicographically smallest candidate
	nextOID = candidates[0].oid
	response = candidates[0].resp
	for i := 1; i < len(candidates); i++ {
		if compareOIDs(candidates[i].oid, nextOID) < 0 {
			nextOID = candidates[i].oid
			response = candidates[i].resp
		}
	}

	// A static row on a metric OID (an operator resource file may carry one)
	// ties with the metric candidate and is listed first; the metric value
	// wins, as it does on GET, so a GET and a walk agree (nl6#1056).
	if metricOID != "" && nextOID == metricOID {
		response = metricVal
	}

	// The live sysUpTime.0 candidate carries no value, so the uptime is
	// formatted here, where it is served. A static sysUpTime.0 row (an
	// operator resource file may still carry one) ties with the live
	// candidate and is listed first; the live value wins, as it does on GET.
	if upLive && nextOID == sysUpTimeOID {
		response = at.uptime()
	}
	response = s.overrideHrSystemUptime(nextOID, response, at)

	// overrideLLDP after overrideIfHC so the dynamic LLDP/ifAlias value wins
	// even when the chosen candidate originated from the static oidIndex
	// (e.g. a statically-shipped ifAlias .18.N on a linked port).
	response = s.overrideIfHC(ifCycler, nextOID, response)
	response = s.overrideLLDP(nextOID, response)
	return nextOID, response
}

// handleGetBulk processes SNMP GetBulk requests
// handleGetBulk implements RFC 3416 §4.2.3 GetBulk processing.
//
// A GETBULK request carries multiple OIDs in its variable-bindings list:
//   - The first nonRepeaters OIDs are treated like GETNEXT (one result each).
//   - The remaining OIDs are "repeater" columns: for each repetition the
//     response contains one GETNEXT result per column, interleaved in order.
//
// Previous implementation only processed the first OID, so OpenNMS's
// multi-column GETBULK requests only ever returned values for the first
// requested column, leaving ifDescr/ifName/ifAlias/ifSpeed as N/A.
func (s *SNMPServer) handleGetBulk(startOID string, requestData []byte) []byte {
	nonRepeaters, maxRepetitions := s.parseGetBulkParams(requestData)
	// Defence in depth. parseGetBulkParams already rejects negatives, but the
	// consequence of one slipping through is a slice-bounds panic that takes
	// the whole simulator down from a single malformed UDP packet — there is no
	// recover() on the serve path. Two guards is the right price for that.
	if nonRepeaters < 0 {
		nonRepeaters = 0
	}
	if maxRepetitions < 0 {
		maxRepetitions = 0
	}

	// Parse every OID from the variable-bindings list.
	allOIDs, ok := s.parseAllOIDsFromRequest(requestData)
	if !ok {
		// A variable-bindings list that is not a valid ASN.1 encoding makes
		// the PDU malformed. RFC 1157 §4.1 step 1 and RFC 3412 §7.2 discard
		// such a datagram rather than answering it; returning nil means no
		// datagram is sent (nl6#537).
		s.logFirstMalformedList(ASN1_GET_BULK)
		return nil
	}
	if len(allOIDs) == 0 {
		// Fallback: use the single OID extracted by the general request parser.
		allOIDs = []string{startOID}
	}

	var responseOIDs []string
	var responseValues []string

	// Build the LLDP served-OID snapshot ONCE for the whole request. A
	// GETBULK issues nonRepeaters + repeaterCols × maxRepetitions GETNEXT
	// lookups; rebuilding the device's entire LLDP/ifAlias view on each was
	// the dominant cost of an Enlinkd fabric walk. One snapshot per request
	// is also more consistent (a single view of link/oper state).
	lldpServed := s.lldpServedOIDs()
	// One reading for the whole request too, for the same reason.
	at := s.takeReading()

	// ── Non-repeater section (GETNEXT semantics) ──────────────────────────
	cap := nonRepeaters
	if cap > len(allOIDs) {
		cap = len(allOIDs)
	}
	for i := 0; i < cap; i++ {
		nextOID, nextVal := s.findNextOIDWithServed(allOIDs[i], lldpServed, at)
		if nextOID == "" {
			nextOID = allOIDs[i]
			nextVal = valueEndOfMibView
		}
		responseOIDs = append(responseOIDs, nextOID)
		responseValues = append(responseValues, nextVal)
	}

	// ── Repeater section (multi-column GETNEXT × maxRepetitions) ──────────
	repeaterCols := allOIDs[cap:] // columns to repeat
	if len(repeaterCols) == 0 || maxRepetitions == 0 {
		return s.createGetBulkResponse(responseOIDs, responseValues, requestData)
	}

	// Bound the WALK, not just the response.
	//
	// Truncation at encode time is what makes the response correct; this is a
	// CPU guard. Without it a request for max-repetitions 1000 across 10 columns
	// walks 10,000 MIB steps to emit the ~60 variable bindings that fit, and a
	// walk step is not cheap here — ~29 SNMP req/s already saturates the cores
	// on the LLDP path.
	//
	// Clamped rather than estimated: minVarbindSize is a floor on what any
	// binding can encode to, so budget/minVarbindSize is a hard ceiling on how
	// many could ever fit. The +1 keeps it from ever under-walking; the encode
	// bound trims whatever is left over, so being generous here costs nothing
	// but being tight would under-fill datagrams.
	// No outer `maxRepetitions > maxFit` test: it made the clamp inert for
	// everything below ~98, so 30 columns x 98 repetitions still walked 2940
	// steps to emit the ~60 bindings that fit — precisely the amplification
	// this guard exists to stop (nl6#489 review).
	//
	// The arithmetic lives in clampBulkWalk, which the v3 handler calls too.
	// It was inlined here and duplicated there, and a comment asserted by hand
	// that the two "divide identically" — the same two-copies-that-agree-today
	// shape this package has paid for twice (nl6#529, nl6#539). One function
	// cannot drift from itself, and it gives the v3 clamp's column argument a
	// wiring test on this side as well (nl6#535 review R11).
	maxRepetitions = clampBulkWalk(maxRepetitions, len(repeaterCols))

	// currentOIDs tracks the "cursor" position in each column.
	currentOIDs := make([]string, len(repeaterCols))
	copy(currentOIDs, repeaterCols)

	// endOfMib[i] == true once column i has exhausted the MIB.
	endOfMib := make([]bool, len(repeaterCols))

	for rep := 0; rep < maxRepetitions; rep++ {
		for col, startCol := range repeaterCols {
			if endOfMib[col] {
				// RFC 3416: pad with the ORIGINAL requested OID + endOfMibView.
				responseOIDs = append(responseOIDs, startCol)
				responseValues = append(responseValues, valueEndOfMibView)
				continue
			}
			nextOID, nextVal := s.findNextOIDWithServed(currentOIDs[col], lldpServed, at)
			if nextOID == "" || nextVal == valueEndOfMibView {
				endOfMib[col] = true
				responseOIDs = append(responseOIDs, startCol)
				responseValues = append(responseValues, valueEndOfMibView)
			} else {
				responseOIDs = append(responseOIDs, nextOID)
				responseValues = append(responseValues, nextVal)
				currentOIDs[col] = nextOID
			}
		}
	}

	return s.createGetBulkResponse(responseOIDs, responseValues, requestData)
}

// handleGetRequestVarbinds answers a multi-variable-binding GET.
//
// It uses the tooBig overflow rule, NOT truncation: RFC 3416 §4.2.1 requires a
// GET response to carry every requested binding or none. Unlike a GETBULK walk,
// the requester has no resume point, so a partial response is a wrong answer it
// cannot detect (nl6#489, design D3).
//
// Multi-binding GET support itself is load-bearing: OpenNMS Enlinkd's
// LldpLocPortGetter bundles lldpLocPortIdSubtype/Id/Desc in one GET, and
// answering only the first binding leaves the discovered topology with no edges
// (nl6#176).
func (s *SNMPServer) handleGetRequestVarbinds(oids []string, requestData []byte) []byte {
	responses := make([]string, len(oids))
	at := s.takeReading()
	for i, o := range oids {
		responses[i] = s.findResponseAt(o, at)
	}
	return s.createGetResponse(oids, responses, requestData)
}

// parseAllOIDsFromRequest extracts every OID from the variable-bindings list
// of an SNMP PDU (GET, GETNEXT, or GETBULK). For GETBULK this returns all
// column starters; for GET/GETNEXT it returns the single requested OID.
//
// The bool reports whether the variable-bindings list PARSED. It is false when
// the list header is present but what follows is not a valid ASN.1 encoding:
// a list length that runs past the datagram; a VarBind that is not a SEQUENCE,
// has an unparseable length, or overruns the list; a name with a tag other
// than OBJECT IDENTIFIER, a length that overruns its VarBind, or content
// decodeOID refuses; or a value that is absent or does not end on the VarBind
// boundary. RFC 1157 §4.1 step 1 and RFC 3412 §7.2 treat all of these as an
// ASN.1 error: the datagram is discarded and no response is sent.
//
// This used to be indistinguishable from "that binding is absent". The loop
// below appended only names that decoded and skipped or broke on everything
// else, so a malformed binding silently vanished and the response came back
// with FEWER bindings than the request carried, against RFC 3416's
// correspondence requirement (nl6#537). The skip was near-unreachable until
// nl6#529 made decodeOID refuse malformed input rather than invent a value for
// it, which is what exposed it.
//
// A caller must distinguish the two zero cases: (nil, false) means malformed,
// discard; (nil, true) means the walk never reached a variable-bindings list
// (the envelope before it was unreadable, or the list is empty), which the
// general request parser's single OID still covers.
func (s *SNMPServer) parseAllOIDsFromRequest(data []byte) ([]string, bool) {
	pos, _, reached := requestVarBindListPos(data)
	if !reached {
		return nil, true
	}
	// VarBindList (SEQUENCE). The walk of the list itself is shared with the
	// SNMPv3 scoped-PDU sibling (parseAllOIDsFromScopedPDU): the two PDUs
	// differ only in the envelope that precedes the list, and a second copy of
	// this loop is exactly the drift this package has paid for twice
	// (nl6#529's encodeOID/appendOID, nl6#539's validateDottedOID).
	return parseVarBindNames(data, pos)
}

// requestVarBindListPos walks a v1/v2c message envelope — outer SEQUENCE,
// version, community, PDU tag and length, request-id, and the two PDU
// INTEGERs — and returns the offset of the variable-bindings list. false means
// the envelope could not be read that far, which parseAllOIDsFromRequest
// reports as the "absent" case (nil, true).
//
// Shared by the GET-family parser and the SET parser (add-snmp-set), so the
// envelope is read one way. Every verdict here is "absent", never "malformed":
// that is the pre-existing contract, and the SET caller decides for itself what
// an unreadable envelope means for a PDU with no fallback OID.
//
// pduEnd is where the PDU's DECLARED length says it ends. The GET-family caller
// ignores it (its list is bounded by the datagram, pre-existing and pinned by
// the wire digest); the SET caller bounds its list by it, as the v3 sibling
// does, so a list that overruns the PDU inside a longer datagram is malformed
// rather than echoed from bytes outside the PDU. Not clamped to len(data): an
// over-declared PDU is the caller's to refuse.
func requestVarBindListPos(data []byte) (pos, pduEnd int, ok bool) {
	pos = 0

	// Outer SEQUENCE
	if pos >= len(data) || data[pos] != ASN1_SEQUENCE {
		return 0, 0, false
	}
	pos++
	outerLen, newPos := parseLength(data, pos)
	if outerLen < 0 {
		return 0, 0, false
	}
	pos = newPos

	// Version (INTEGER)
	if pos >= len(data) || data[pos] != ASN1_INTEGER {
		return 0, 0, false
	}
	pos++
	verLen, newPos := parseLength(data, pos)
	if verLen < 0 {
		return 0, 0, false
	}
	pos = newPos + verLen

	// Community (OCTET STRING)
	if pos >= len(data) || data[pos] != ASN1_OCTET_STRING {
		return 0, 0, false
	}
	pos++
	commLen, newPos := parseLength(data, pos)
	if commLen < 0 {
		return 0, 0, false
	}
	pos = newPos + commLen

	// PDU tag (any: GET / GETNEXT / GETBULK / SET / …)
	if pos >= len(data) {
		return 0, 0, false
	}
	pos++ // consume PDU type byte
	pduLen, newPos := parseLength(data, pos)
	if pduLen < 0 {
		return 0, 0, false
	}
	pos = newPos
	pduEnd = newPos + pduLen

	// Request-ID, then error-status / non-repeaters, then error-index /
	// max-repetitions: three INTEGERs.
	for i := 0; i < 3; i++ {
		if pos >= len(data) || data[pos] != ASN1_INTEGER {
			return 0, 0, false
		}
		pos++
		n, newPos := parseLength(data, pos)
		if n < 0 {
			return 0, 0, false
		}
		pos = newPos + n
	}

	return pos, pduEnd, true
}

// snmpVarBind is one variable binding of a request with its VALUE kept: the
// name, the value's ASN.1 tag and the value's raw content octets.
//
// GET / GETNEXT / GETBULK never need this — a manager sends NULL values — so
// parseVarBindNames drops the value after checking its shape. A SET is the
// first PDU whose values matter (add-snmp-set).
type snmpVarBind struct {
	name    string
	tag     byte
	content []byte
}

// parseVarBinds is parseVarBindNames with the values kept. It walks a
// variable-bindings list starting at the offset of its SEQUENCE tag and
// returns every binding (name, value tag, value content) in order, plus the
// list's CONTENTS bytes — everything between the list header and its end — so
// a SET response can echo the request's bindings byte-for-byte (RFC 3416
// §4.2.5: the Response-PDU's variable-bindings field is "identical to the
// request", in success and in every error case).
//
// Same contract as parseVarBindNames and the same bounds discipline, stated
// once there: (nil, nil, false) is malformed → discard; (nil, nil, true) is a
// list header never reached. An EMPTY list returns a non-nil empty slice, so a
// SET caller can tell "no bindings" from "no list".
//
// A SEPARATE function rather than a value-returning parseVarBindNames,
// deliberately: the GET-family callers run on every read of every device, and
// a shared parser that allocates per binding for values nobody reads is a
// serve-path regression the wire digests cannot see.
func parseVarBinds(data []byte, pos int) ([]snmpVarBind, []byte, bool) {
	if pos >= len(data) || data[pos] != ASN1_SEQUENCE {
		return nil, nil, true
	}
	pos++
	vbListLen, newPos := parseLength(data, pos)
	if vbListLen < 0 {
		return nil, nil, true
	}
	pos = newPos
	if vbListLen > len(data)-pos {
		return nil, nil, false
	}
	end := pos + vbListLen
	contents := data[pos:end]

	binds := []snmpVarBind{}
	for pos < end {
		if data[pos] != ASN1_SEQUENCE {
			return nil, nil, false
		}
		pos++
		vbLen, newPos := parseLength(data, pos)
		if vbLen < 0 {
			return nil, nil, false
		}
		pos = newPos
		if vbLen > end-pos {
			return nil, nil, false
		}
		nextVarBind := pos + vbLen

		// Name.
		if pos >= nextVarBind || data[pos] != ASN1_OID {
			return nil, nil, false
		}
		pos++
		oidLen, newPos := parseLength(data, pos)
		if oidLen < 0 || oidLen > nextVarBind-newPos {
			return nil, nil, false
		}
		oid := decodeOID(data[newPos : newPos+oidLen])
		if oid == "" {
			return nil, nil, false
		}
		pos = newPos + oidLen

		// Value: exactly one TLV of any tag, ending on the VarBind boundary.
		if pos >= nextVarBind {
			return nil, nil, false
		}
		tag := data[pos]
		pos++
		valLen, newPos := parseLength(data, pos)
		if valLen < 0 || valLen > nextVarBind-newPos || newPos+valLen != nextVarBind {
			return nil, nil, false
		}
		binds = append(binds, snmpVarBind{name: oid, tag: tag, content: data[newPos:nextVarBind]})
		pos = nextVarBind
	}

	return binds, contents, true
}

// parseVarBindNames walks a variable-bindings list, starting at the offset of
// its SEQUENCE tag, and returns every binding NAME in order.
//
// The bool carries parseAllOIDsFromRequest's contract, which is documented
// there: false means the list is malformed and the datagram is discarded;
// (nil, true) means the list header was never reached (or the list is empty),
// which the caller's single parsed OID still covers.
//
// `data` must already be bounded by the container the list sits in — for v3
// that is the PDU, not the datagram (the nl6#537 rule).
func parseVarBindNames(data []byte, pos int) ([]string, bool) {
	var oids []string

	if pos >= len(data) || data[pos] != ASN1_SEQUENCE {
		return oids, true
	}
	pos++
	vbListLen, newPos := parseLength(data, pos)
	if vbListLen < 0 {
		return oids, true
	}
	pos = newPos
	end := pos + vbListLen

	// From here on the list header the requester DID send has been read, so
	// every structural failure is an ASN.1 error in that list and reports
	// malformed rather than breaking out with a partial list: a break here
	// answered the bindings before the defect and dropped the rest, the same
	// short-list symptom as a bad name (nl6#537). That starts with the list's
	// own length: one that runs past the datagram used to end the loop at the
	// datagram edge with whatever had parsed so far.
	if end > len(data) {
		return nil, false
	}

	// Walk every VarBind: SEQUENCE { name OBJECT IDENTIFIER, value ANY }.
	// Every length is bounded by the VarBind it sits in, not by the datagram,
	// because a name bounded only by the datagram reads across into the next
	// binding's bytes and decodes to an OID nobody sent (the nl6#529 class of
	// defect, one level up).
	for pos < end {
		if data[pos] != ASN1_SEQUENCE {
			return nil, false
		}
		pos++
		vbLen, newPos := parseLength(data, pos)
		if vbLen < 0 {
			return nil, false
		}
		pos = newPos
		nextVarBind := pos + vbLen
		if nextVarBind > end {
			return nil, false // VarBind claims to extend beyond declared VarBindList boundary
		}

		// Name. A tag other than OBJECT IDENTIFIER, a length that overruns
		// the VarBind, or content decodeOID refuses (including the empty
		// "06 00") is a name field that is present but not a valid OID.
		if pos >= nextVarBind || data[pos] != ASN1_OID {
			return nil, false
		}
		pos++
		oidLen, newPos := parseLength(data, pos)
		if oidLen < 0 || newPos+oidLen > nextVarBind {
			return nil, false
		}
		oid := decodeOID(data[newPos : newPos+oidLen])
		if oid == "" {
			return nil, false
		}
		oids = append(oids, oid)
		pos = newPos + oidLen

		// Value: exactly one TLV of any tag, ending on the VarBind boundary.
		// A VarBind with no value, or with bytes after the value, is not the
		// SEQUENCE RFC 1157 defines.
		if pos >= nextVarBind {
			return nil, false
		}
		pos++
		valLen, newPos := parseLength(data, pos)
		if valLen < 0 || newPos+valLen != nextVarBind {
			return nil, false
		}

		pos = nextVarBind
	}

	return oids, true
}

// parseGetBulkParams extracts non-repeaters and max-repetitions from GetBulk request
func (s *SNMPServer) parseGetBulkParams(data []byte) (int, int) {
	// Default values
	nonRepeaters := 0
	maxRepetitions := 10

	// Find the GetBulk PDU in the message
	// Structure: [SEQUENCE][version][community][GetBulk PDU]
	// GetBulk PDU: [PDU Type][Length][Request-ID][Non-Repeaters][Max-Repetitions][Variable Bindings]

	pos := 0
	// Skip outer SEQUENCE
	if pos >= len(data) || data[pos] != ASN1_SEQUENCE {
		return nonRepeaters, maxRepetitions
	}
	pos++
	// Every declared length below is tested for parseLength's -1 failure
	// signal before it moves the cursor. Without that arm `pos = newPos + n`
	// with n == -1 walks the cursor BACKWARD onto a byte already consumed, and
	// this function then parses a GETBULK PDU out of bytes that are not one:
	// the nl6#560 reproducer lands the cursor on a community length octet of
	// 0xa5, which is also ASN1_GET_BULK, and reports non-repeaters 12336 for a
	// datagram getPDUType correctly declines. A failed length read means the
	// envelope is not readable, so the answer is the documented defaults —
	// exactly what every sibling guard in this function already returns.
	//
	// The two CONTAINER lengths (this one and the PDU's) do more than pass a
	// sign test: each reslices the buffer to what it declares, so every read
	// after it is bounded by the container it sits in rather than by the
	// datagram (the nl6#537 rule). A guard that reads a length only to check
	// its sign invites the next reader to assume a bound that is not there.
	outerLen, newPos := parseLength(data, pos)
	if outerLen < 0 || newPos+outerLen > len(data) {
		return nonRepeaters, maxRepetitions
	}
	pos = newPos
	data = data[:newPos+outerLen]

	// Skip version
	if pos >= len(data) || data[pos] != ASN1_INTEGER {
		return nonRepeaters, maxRepetitions
	}
	pos++
	verLen, newPos := parseLength(data, pos)
	if verLen < 0 {
		return nonRepeaters, maxRepetitions
	}
	pos = newPos + verLen

	// Skip community
	if pos >= len(data) || data[pos] != ASN1_OCTET_STRING {
		return nonRepeaters, maxRepetitions
	}
	pos++
	commLen, newPos := parseLength(data, pos)
	if commLen < 0 {
		return nonRepeaters, maxRepetitions
	}
	pos = newPos + commLen

	// Now we're at the GetBulk PDU
	if pos >= len(data) || data[pos] != ASN1_GET_BULK {
		return nonRepeaters, maxRepetitions
	}
	pos++
	pduLen, newPos := parseLength(data, pos)
	if pduLen < 0 || newPos+pduLen > len(data) {
		return nonRepeaters, maxRepetitions
	}
	pos = newPos
	// The three parameter INTEGERs below belong to THIS PDU. Bounding them by
	// the datagram instead would read a request-id, a non-repeaters or a
	// max-repetitions out of bytes that follow the PDU, which is the same
	// read-past-the-container fault nl6#537 fixed one level up.
	data = data[:newPos+pduLen]

	// Skip request-id
	if pos >= len(data) || data[pos] != ASN1_INTEGER {
		return nonRepeaters, maxRepetitions
	}
	pos++
	reqIdLen, newPos := parseLength(data, pos)
	if reqIdLen < 0 {
		return nonRepeaters, maxRepetitions
	}
	pos = newPos + reqIdLen

	// Parse non-repeaters
	if pos >= len(data) || data[pos] != ASN1_INTEGER {
		return nonRepeaters, maxRepetitions
	}
	pos++
	nonRepLen, newPos := parseLength(data, pos)
	if nonRepLen < 0 {
		return nonRepeaters, maxRepetitions
	}
	pos = newPos
	if v, ok := parseBERInt(data, pos, nonRepLen); ok && v >= 0 {
		// Clamped HERE, not after the parse: six early returns follow, and a
		// negative reaching handleGetBulk becomes `allOIDs[cap:]` with a
		// negative index — a slice-bounds panic on the inline serve path, with
		// no recover() anywhere, from one malformed packet (nl6#489 review).
		nonRepeaters = v
	}
	pos += nonRepLen

	// Parse max-repetitions
	if pos >= len(data) || data[pos] != ASN1_INTEGER {
		return nonRepeaters, maxRepetitions
	}
	pos++
	maxRepLen, newPos := parseLength(data, pos)
	if maxRepLen < 0 {
		return nonRepeaters, maxRepetitions
	}
	pos = newPos
	// RFC 3416 §4.2.3 defines max-repetitions as non-negative; a negative value
	// is rejected at the parse site for the same reason as non-repeaters above.
	if v, ok := parseBERInt(data, pos, maxRepLen); ok && v >= 0 {
		maxRepetitions = v
	}

	// log.Printf("SNMP %s: GetBulk parsed parameters - nonRepeaters: %d, maxRepetitions: %d",
	//	s.device.ID, nonRepeaters, maxRepetitions)

	return nonRepeaters, maxRepetitions
}

// minVarbindSize is a floor on the encoded size of one variable binding:
// SEQUENCE header (2) + the shortest plausible OID TLV (2 + ~8) + the shortest
// value TLV (2 + 1). Deliberately an UNDER-estimate — it is used only to cap
// how far the GETBULK walk runs, and under-estimating means walking slightly
// too far, which the encode-time bound then trims. Over-estimating would stop
// the walk early and under-fill datagrams.
const minVarbindSize = 15

// parseBERInt decodes a BER INTEGER's content octets (two's complement,
// big-endian) at `pos` for `length` bytes.
//
// The previous implementation read only single-byte content, which looks like a
// 255 ceiling but is actually a 127 one: BER encodes any value >= 128 in two
// bytes, because the leading 0x00 is what keeps it positive. Everything above
// 127 therefore fell back to the default of 10 — silently, and right in the
// middle of the range operators tune `max-repetitions` to (nl6#489).
//
// That mattered beyond correctness: an operator testing max-repetitions=200 got
// 10, the collector performed 20x the round-trips, and the benchmark reported a
// plausible number describing a configuration nobody chose.
//
// Returns false when the content is absent, truncated, or wider than an int64
// can hold — callers keep their existing default in that case.
func parseBERInt(data []byte, pos, length int) (int, bool) {
	if length <= 0 || pos+length > len(data) {
		return 0, false
	}
	// Skip leading 0x00 padding before measuring width. Encoders that pad to a
	// fixed field width emit legal INTEGERs wider than 8 octets, and rejecting
	// those outright would make the caller keep its default — the same "value
	// silently replaced by a default" failure this function exists to remove.
	start, end := pos, pos+length
	for start < end-1 && data[start] == 0x00 && data[start+1]&0x80 == 0 {
		start++
	}
	if end-start > 8 {
		return 0, false
	}
	v := int64(int8(data[start])) // sign-extend from the first significant octet
	for i := start + 1; i < end; i++ {
		v = v<<8 | int64(data[i])
	}
	return int(v), true
}

// overrideIfHC replaces staticResp with the live cycler value for any ifTable
// or ifXTable OID the IfCounterCycler owns (octets, HC packets, Counter32
// shadows, errors, discards — see if_counters.go for the full column list).
// Returns staticResp unchanged for OIDs outside those trees, or for in-tree
// OIDs the cycler does not own (e.g. ifDescr). Used by findNextOID to return
// live counter values during walks where the candidate OID originated from
// the static oidIndex.
//
// The caller passes the *IfCounterCycler it already Load()ed at the top of
// its function so the whole GETNEXT step reads a single consistent cycler
// snapshot. A concurrent Store between the caller's Load and this call
// would otherwise make the candidate-selection decision and the value
// override disagree.
func (s *SNMPServer) overrideIfHC(ic *IfCounterCycler, oid, staticResp string) string {
	if ic == nil {
		return staticResp
	}
	// Fast pre-check: dynamic IF-MIB OIDs live under ifTable
	// (.1.3.6.1.2.1.2.2.1.) or ifXTable (.1.3.6.1.2.1.31.1.1.1.). Skip
	// the cycler dispatch for OIDs outside both trees (the vast
	// majority of the MIB).
	if !strings.HasPrefix(oid, ".1.3.6.1.2.1.2.2.1.") && !strings.HasPrefix(oid, ".1.3.6.1.2.1.31.1.1.1.") {
		return staticResp
	}
	if dynVal := ic.GetDynamic(oid); dynVal != "" {
		return dynVal
	}
	return staticResp
}

// overrideHrSystemUptime serves the live hrSystemUptime.0 on a walk. Its row
// stays in the static index as the marker, so a walk reaches it on either
// route as the static successor, and the live value replaces the row's
// (nl6#1087). A walk reaches the OID only through its row, so the marker check
// is a guard: it keeps the rule in one place if a dynamic source ever serves
// the OID.
func (s *SNMPServer) overrideHrSystemUptime(oid, resp string, at requestReading) string {
	if oid != hrSystemUptimeOID || !at.booted || !s.device.servesHrSystemUptime() {
		return resp
	}
	return at.uptime()
}

// getMetricValue returns the cycling metric value for a dynamic OID at point p,
// or empty string if the OID is not a metric OID for this device.
func (s *SNMPServer) getMetricValue(oid string, p int) string {
	metricOIDs := GetMetricOIDs(s.device.resourceFile)
	if metricOIDs == nil {
		return ""
	}
	metricType, exists := metricOIDs[oid]
	if !exists {
		return ""
	}
	switch metricType {
	case MetricCPUPercent:
		return s.device.metricsCycler.GetCPUPercent(p)
	case MetricMemUsed:
		return s.device.metricsCycler.GetMemUsed(p)
	case MetricMemFree:
		return s.device.metricsCycler.GetMemFree(p)
	case MetricMemTotal:
		return s.device.metricsCycler.GetMemTotal()
	case MetricMemUsedPct:
		return s.device.metricsCycler.GetMemUsedPercent(p)
	case MetricTemperature:
		return s.device.metricsCycler.GetTemperature(p)
	case MetricTemperatureTenths:
		return strconv.Itoa(s.device.metricsCycler.tempPoints[p] * 10)
	// hrStorage row 1 counts hrStorageAllocationUnits.1, not KB (nl6#1056).
	case MetricHrStorageSize:
		return kbInStorageUnits(s.device.metricsCycler.memTotal, s.device.hrStorageUnits)
	case MetricHrStorageUsed:
		return kbInStorageUnits(s.device.metricsCycler.memUsed[p], s.device.hrStorageUnits)
	// hrStorage row 3 is RAM plus swap, in hrStorageAllocationUnits.3.
	case MetricHrVirtualMemorySize:
		return kbInStorageUnits(s.device.metricsCycler.memTotal+s.device.metricsCycler.swapKB, s.device.hrVirtualMemoryUnits)
	case MetricHrVirtualMemoryUsed:
		return kbInStorageUnits(s.device.metricsCycler.memUsed[p]+s.device.metricsCycler.swapUsedKB, s.device.hrVirtualMemoryUnits)
	// hrMemorySize.0 is KBytes, Integer32 (nl6#1088).
	case MetricHrMemorySize:
		return kbytesClamped(s.device.metricsCycler.memTotal)
	// Vendor memory objects in their MIB's unit.
	case MetricPoolUsedBytes32:
		used, _ := s.device.metricsCycler.PoolBytes32(p)
		return strconv.FormatInt(used, 10)
	case MetricPoolFreeBytes32:
		_, free := s.device.metricsCycler.PoolBytes32(p)
		return strconv.FormatInt(free, 10)
	case MetricPoolTotalBytes32:
		used, free := s.device.metricsCycler.PoolBytes32(p)
		return strconv.FormatInt(used+free, 10)
	case MetricMemTotalBytes64:
		return strconv.FormatInt(s.device.metricsCycler.memTotal*1024, 10)
	case MetricMemUsedBytes64:
		return strconv.FormatInt(s.device.metricsCycler.memUsed[p]*1024, 10)
	case MetricMemFreeBytes64:
		return strconv.FormatInt(s.device.metricsCycler.memFreeKB(p)*1024, 10)
	case MetricMemTotalMB:
		return strconv.FormatInt(s.device.metricsCycler.memTotal/1024, 10)
	case MetricMemFreeMB:
		return strconv.FormatInt(s.device.metricsCycler.memFreeKB(p)/1024, 10)
	// GPU metric types (NVIDIA DCGM)
	case MetricGPUUtil:
		return s.device.metricsCycler.GetGPUUtil(parseGPUIndexFromOID(oid), p)
	case MetricGPUMemUsed:
		return s.device.metricsCycler.GetGPUMemUsed(parseGPUIndexFromOID(oid), p)
	case MetricGPUMemTotal:
		return s.device.metricsCycler.GetGPUMemTotal(parseGPUIndexFromOID(oid))
	case MetricGPUTemp:
		return s.device.metricsCycler.GetGPUTemp(parseGPUIndexFromOID(oid), p)
	case MetricGPUPower:
		return s.device.metricsCycler.GetGPUPower(parseGPUIndexFromOID(oid), p)
	case MetricGPUFanSpeed:
		return s.device.metricsCycler.GetGPUFanSpeed(parseGPUIndexFromOID(oid), p)
	case MetricGPUClockSM:
		return s.device.metricsCycler.GetGPUClockSM(parseGPUIndexFromOID(oid), p)
	case MetricGPUClockMem:
		return s.device.metricsCycler.GetGPUClockMem(parseGPUIndexFromOID(oid), p)
	}
	return ""
}
