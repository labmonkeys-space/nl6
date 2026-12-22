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
	"fmt"
	"math/rand/v2"
	"net"
	"path/filepath"
	"strings"
)

// resourceDirName turns a resource filename (e.g. "cisco_catalyst_9500.json")
// into the per-device-type directory name as it appears on disk under
// `resources/` (e.g. "cisco_catalyst_9500"). Underscores are preserved — this
// is the key used for per-type catalog overlays (trap / syslog) and must
// match the resource-tree layout exactly. Returns "" for empty input.
func resourceDirName(resourceFile string) string {
	if resourceFile == "" {
		return ""
	}
	name := strings.ToLower(filepath.Base(resourceFile))
	return strings.TrimSuffix(name, ".json")
}

// resourceFileKey maps whatever a create request or a device carries as its
// resource file ("cisco_ios", "cisco_ios.json", "resources/cisco_ios.json")
// to the ".json" form the curated capability maps are keyed on. The create
// API requires the suffix (validateResourceFilename, nl6#538), but the flow,
// optical and NBAR2 gates run BEFORE that validation, so a bare slug used to
// reach them raw and get a WRONG verdict: NBAR2 refused a capable type with
// a capability 400 instead of the name error, and flow let an incapable type
// past its gate. Found by the first wire capture of Plan C, not by a test,
// because every test wrote the suffix.
func resourceFileKey(resourceFile string) string {
	if resourceFile == "" {
		return ""
	}
	return resourceDirName(resourceFile) + ".json"
}

// slugifyDeviceType turns a resource filename (e.g. "cisco_catalyst_9500.json")
// into a lowercase, URL-/hostname-safe slug (e.g. "cisco-catalyst-9500").
// Any character outside [a-z0-9-] becomes '-', consecutive hyphens collapse,
// and leading/trailing hyphens are trimmed. Returns "" when resourceFile is
// empty or the result would be empty.
func slugifyDeviceType(resourceFile string) string {
	if resourceFile == "" {
		return ""
	}
	name := strings.ToLower(filepath.Base(resourceFile))
	name = strings.TrimSuffix(name, ".json")
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	result := b.String()
	for strings.Contains(result, "--") {
		result = strings.ReplaceAll(result, "--", "-")
	}
	return strings.Trim(result, "-")
}

// Global lists for generating random device names
var devicePrefixes = []string{
	"CORE", "EDGE", "ACCESS", "DIST", "AGG", "LEAF", "SPINE", "BORDER", "PE", "CE",
	"WAN", "LAN", "DMZ", "MGMT", "OOB", "BACKUP", "PRIMARY", "SECONDARY", "MAIN", "AUX",
	"HQ", "DC", "BR", "SITE", "CAMPUS", "BLDG", "FLOOR", "RACK", "ROW", "ZONE",
	"NORTH", "SOUTH", "EAST", "WEST", "CENTRAL", "UPPER", "LOWER", "FRONT", "REAR", "MID",
	"PROD", "DEV", "TEST", "STAGE", "LAB", "DEMO", "PILOT", "TRAIN", "TEMP", "MAINT",
}

var deviceTypes = []string{
	"RTR", "SWH", "FWL", "LB", "AP", "GW", "PX", "SRV", "HOST", "NODE",
	"ROUTER", "SWITCH", "FIREWALL", "PROXY", "GATEWAY", "BRIDGE", "HUB", "REPEATER", "MODEM", "ADAPTER",
}

var deviceLocations = []string{
	"NYC", "LAX", "CHI", "MIA", "SEA", "DEN", "ATL", "BOS", "PHX", "DAL",
	"LON", "PAR", "FRA", "AMS", "MAD", "ROM", "BER", "VIE", "ZUR", "MIL",
	"TOK", "SIN", "HKG", "SYD", "MEL", "BOM", "DEL", "BLR", "HYD", "CHE",
	"TOR", "VAN", "MTL", "CAL", "EDM", "WPG", "HAL", "OTT", "QUE", "SAS",
}

var animalNames = []string{
	"WOLF", "TIGER", "EAGLE", "HAWK", "LION", "BEAR", "SHARK", "FALCON", "LYNX", "PANTHER",
	"COBRA", "VIPER", "PYTHON", "MAMBA", "DRAGON", "PHOENIX", "GRIFFIN", "PEGASUS", "HYDRA", "KRAKEN",
	"RHINO", "BUFFALO", "BISON", "MOOSE", "STAG", "BUCK", "RAM", "BULL", "STALLION", "MUSTANG",
}

var mythNames = []string{
	"ATLAS", "TITAN", "HERCULES", "APOLLO", "ARES", "ZEUS", "THOR", "ODIN", "LOKI", "FREYA",
	"ARTEMIS", "ATHENA", "DIANA", "MARS", "VENUS", "NEPTUNE", "PLUTO", "MERCURY", "SATURN", "JUPITER",
	"ORION", "ANDROMEDA", "CASSIOPEIA", "VEGA", "ALTAIR", "SIRIUS", "RIGEL", "BETELGEUSE", "POLARIS", "ANTARES",
}

// randomDeviceName is the sysName generator reserveSysName draws from. A
// package-level var so a test can substitute a tiny or constant pool and
// force the redraw and fallback branches, which the real generator reaches
// only at fleet scale. A substitute may ignore the generator.
var randomDeviceName = getRandomDeviceName

// maxSysNameDraws bounds the redraws in reserveSysName. At 30,000 devices of
// one type a draw hits a held name with probability about 0.37, so 64 misses
// in a row is below 1e-27; the bound exists so the loop provably terminates
// if the word lists ever shrink.
const maxSysNameDraws = 64

// reserveSysName draws a sysName that no live device holds and reserves it.
// The draws are a function of ip: the same address draws the same sequence of
// names in every process, so the name returned depends only on ip, typeSlug
// and the names held when it is called. A batch that reserves in ascending IP
// order therefore reproduces its names at every start.
//
// A held draw is redrawn; if every draw within maxSysNameDraws is held, the first
// draw gets the device IPv4 appended as "-a-b-c-d", which is unique because
// live device IPs are. Both creation paths MUST reserve through
// reserveDeviceIdentity, which calls it, and release on every exit that drops
// the device.
func (sm *SimulatorManager) reserveSysName(typeSlug string, ip net.IP) string {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	inUse := sm.sysNamesLocked()
	// One generator for the first draw and every redraw, so a redraw is the
	// next name of this device's stream and not a draw another device moved.
	rng := newSeededRand(deviceSeed(ip) ^ sysNameSeedSalt)
	var first string
	for i := 0; i < maxSysNameDraws; i++ {
		name := randomDeviceName(rng, typeSlug)
		if i == 0 {
			first = name
		}
		if _, held := inUse[name]; !held {
			inUse[name] = struct{}{}
			return name
		}
	}
	name := first + "-" + strings.ReplaceAll(ip.String(), ".", "-")
	inUse[name] = struct{}{}
	return name
}

// sysNamesLocked returns sm.sysNamesInUse, made on first use. The caller holds
// sm.mu.
func (sm *SimulatorManager) sysNamesLocked() map[string]struct{} {
	if sm.sysNamesInUse == nil {
		sm.sysNamesInUse = make(map[string]struct{})
	}
	return sm.sysNamesInUse
}

// releaseSysName returns a device's sysName to the pool.
func (sm *SimulatorManager) releaseSysName(name string) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.releaseSysNameLocked(name)
}

// releaseSysNameLocked is releaseSysName for a caller already holding sm.mu.
func (sm *SimulatorManager) releaseSysNameLocked(name string) {
	delete(sm.sysNamesInUse, name)
}

// getRandomDeviceName draws a device name from rng, using various patterns.
// When typeSlug is non-empty it is appended as a suffix (e.g. "-cisco-catalyst-9500").
// The result is always lowercase.
func getRandomDeviceName(rng *rand.Rand, typeSlug string) string {

	// Choose a random pattern for the device name
	patterns := []func() string{
		// Pattern 1: PREFIX-TYPE-NUMBER (e.g., CORE-RTR-01)
		func() string {
			prefix := devicePrefixes[rng.IntN(len(devicePrefixes))]
			devType := deviceTypes[rng.IntN(len(deviceTypes))]
			number := rng.IntN(99) + 1
			return fmt.Sprintf("%s-%s-%02d", prefix, devType, number)
		},
		// Pattern 2: LOCATION-PREFIX-NUMBER (e.g., NYC-CORE-03)
		func() string {
			location := deviceLocations[rng.IntN(len(deviceLocations))]
			prefix := devicePrefixes[rng.IntN(len(devicePrefixes))]
			number := rng.IntN(99) + 1
			return fmt.Sprintf("%s-%s-%02d", location, prefix, number)
		},
		// Pattern 3: ANIMAL-NUMBER (e.g., WOLF-07)
		func() string {
			animal := animalNames[rng.IntN(len(animalNames))]
			number := rng.IntN(99) + 1
			return fmt.Sprintf("%s-%02d", animal, number)
		},
		// Pattern 4: MYTH-LOCATION (e.g., ATLAS-NYC)
		func() string {
			myth := mythNames[rng.IntN(len(mythNames))]
			location := deviceLocations[rng.IntN(len(deviceLocations))]
			return fmt.Sprintf("%s-%s", myth, location)
		},
		// Pattern 5: PREFIX-LOCATION-TYPE (e.g., CORE-NYC-SWH)
		func() string {
			prefix := devicePrefixes[rng.IntN(len(devicePrefixes))]
			location := deviceLocations[rng.IntN(len(deviceLocations))]
			devType := deviceTypes[rng.IntN(len(deviceTypes))]
			return fmt.Sprintf("%s-%s-%s", prefix, location, devType)
		},
		// Pattern 6: TYPE-ANIMAL-NUMBER (e.g., RTR-HAWK-12)
		func() string {
			devType := deviceTypes[rng.IntN(len(deviceTypes))]
			animal := animalNames[rng.IntN(len(animalNames))]
			number := rng.IntN(99) + 1
			return fmt.Sprintf("%s-%s-%02d", devType, animal, number)
		},
	}

	// Select a random pattern and generate the name
	pattern := patterns[rng.IntN(len(patterns))]
	name := pattern()
	if typeSlug != "" {
		name = name + "-" + typeSlug
	}
	return strings.ToLower(name)
}
