/*
 * Copyright 2025 Sharon Aicler (saichler@gmail.com)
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
	"math"
	"strconv"
)

// MetricOIDType identifies which cycling metric an OID maps to.
type MetricOIDType int

const (
	MetricCPUPercent  MetricOIDType = iota // CPU utilization %
	MetricMemUsed                          // Memory used (KB)
	MetricMemFree                          // Memory free (KB)
	MetricMemTotal                         // Memory total (KB, constant)
	MetricMemUsedPct                       // Memory used % (for vendors that report %)
	MetricTemperature                      // Temperature in Celsius

	// hrStorage row 1, in hrStorageAllocationUnits.1 rather than KB (nl6#1056)
	MetricHrStorageSize // Memory total (constant)
	MetricHrStorageUsed // Memory used

	// hrStorage row 3, virtual memory: RAM plus swap, in
	// hrStorageAllocationUnits.3
	MetricHrVirtualMemorySize // RAM plus swap total (constant)
	MetricHrVirtualMemoryUsed // RAM plus swap used

	// hrMemorySize.0, in KBytes clamped to Integer32 (nl6#1088)
	MetricHrMemorySize // Memory total (constant)

	// Vendor memory objects in their MIB's own unit. Each vendor OID carries
	// the type its MIB object means, checked by TestVendorMemoryOIDsMatchTheirMIB
	// against testdata/mibs/vendor_memory_objects.tsv.
	//
	// A byte pool in Gauge32 columns: the device's memory capped at 2^32-1
	// bytes, split at the engine's ratio (MetricsCycler.PoolBytes32).
	MetricPoolUsedBytes32  // Pool used (bytes)
	MetricPoolFreeBytes32  // Pool free (bytes)
	MetricPoolTotalBytes32 // Pool size (bytes, constant)
	// Physical memory in Counter64 bytes, unclamped.
	MetricMemTotalBytes64 // Memory total (bytes, constant)
	MetricMemUsedBytes64  // Memory used (bytes)
	MetricMemFreeBytes64  // Memory free (bytes)
	// Physical memory in MB, rounded down.
	MetricMemTotalMB // Memory total (MB, constant)
	MetricMemFreeMB  // Memory free (MB)

	// A vendor temperature object in its MIB's unit, checked by
	// TestVendorCPUTempOIDsMatchTheirMIB against
	// testdata/mibs/vendor_cpu_temp_objects.tsv.
	MetricTemperatureTenths // Temperature in tenths of a degree Celsius

	// GPU-specific metric types (NVIDIA DCGM)
	MetricGPUUtil     MetricOIDType = iota + 10 // GPU compute utilization %
	MetricGPUMemUsed                            // GPU VRAM used (MB)
	MetricGPUMemTotal                           // GPU VRAM total (MB, constant)
	MetricGPUTemp                               // GPU temperature (Celsius)
	MetricGPUPower                              // GPU power draw (Watts)
	MetricGPUFanSpeed                           // GPU fan speed %
	MetricGPUClockSM                            // GPU SM clock (MHz)
	MetricGPUClockMem                           // GPU memory clock (MHz)
)

// vendorOIDs maps resource file names to their vendor-specific metric OIDs.
var vendorOIDs = map[string]map[string]MetricOIDType{

	// --- Cisco devices ---
	"cisco_ios.json": {
		".1.3.6.1.4.1.9.9.109.1.1.1.1.5.1": MetricCPUPercent,      // cpmCPUTotal5min
		".1.3.6.1.4.1.9.9.48.1.1.1.5.1":    MetricPoolUsedBytes32, // ciscoMemoryPoolUsed
		".1.3.6.1.4.1.9.9.48.1.1.1.6.1":    MetricPoolFreeBytes32, // ciscoMemoryPoolFree
		".1.3.6.1.4.1.9.9.13.1.3.1.3.1":    MetricTemperature,     // ciscoEnvMonTemperatureStatusValue
	},
	"cisco_catalyst_9500.json": {
		".1.3.6.1.4.1.9.9.109.1.1.1.1.5.1": MetricCPUPercent,      // cpmCPUTotal5min
		".1.3.6.1.4.1.9.9.48.1.1.1.5.1":    MetricPoolUsedBytes32, // ciscoMemoryPoolUsed
		".1.3.6.1.4.1.9.9.48.1.1.1.6.1":    MetricPoolFreeBytes32, // ciscoMemoryPoolFree
		".1.3.6.1.4.1.9.9.13.1.3.1.3.1":    MetricTemperature,     // ciscoEnvMonTemperatureStatusValue
		".1.3.6.1.4.1.9.9.13.1.3.1.7.1":    MetricTemperature,     // ciscoEnvMonTemperatureStatusValueRev1
	},
	"cisco_nexus_9500.json": {
		".1.3.6.1.4.1.9.9.109.1.1.1.1.5.1": MetricCPUPercent,      // cpmCPUTotal5min
		".1.3.6.1.4.1.9.9.48.1.1.1.5.1":    MetricPoolUsedBytes32, // ciscoMemoryPoolUsed
		".1.3.6.1.4.1.9.9.48.1.1.1.6.1":    MetricPoolFreeBytes32, // ciscoMemoryPoolFree
		".1.3.6.1.4.1.9.9.91.1.1.1.1.4.2":  MetricTemperature,     // entSensorValue (CISCO-ENTITY-SENSOR-MIB)
	},
	// The ASR 9902 serves CISCO-PROCESS-MIB, CISCO-MEMORY-POOL-MIB and
	// CISCO-ENTITY-SENSOR-MIB the same way the asr9k profile does.
	"cisco_asr9902.json": {
		".1.3.6.1.4.1.9.9.109.1.1.1.1.5.1": MetricCPUPercent,      // cpmCPUTotal5min
		".1.3.6.1.4.1.9.9.48.1.1.1.5.1":    MetricPoolUsedBytes32, // ciscoMemoryPoolUsed
		".1.3.6.1.4.1.9.9.48.1.1.1.6.1":    MetricPoolFreeBytes32, // ciscoMemoryPoolFree
		".1.3.6.1.4.1.9.9.91.1.1.1.1.4.10": MetricTemperature,     // entSensorValue (CISCO-ENTITY-SENSOR-MIB)
	},
	"asr9k.json": {
		".1.3.6.1.4.1.9.9.109.1.1.1.1.5.1": MetricCPUPercent,      // cpmCPUTotal5min
		".1.3.6.1.4.1.9.9.48.1.1.1.5.1":    MetricPoolUsedBytes32, // ciscoMemoryPoolUsed
		".1.3.6.1.4.1.9.9.48.1.1.1.6.1":    MetricPoolFreeBytes32, // ciscoMemoryPoolFree
		".1.3.6.1.4.1.9.9.91.1.1.1.1.4.2":  MetricTemperature,     // entSensorValue (CISCO-ENTITY-SENSOR-MIB)
	},
	"cisco_crs_x.json": {
		".1.3.6.1.4.1.9.9.109.1.1.1.1.5.1": MetricCPUPercent,      // cpmCPUTotal5min
		".1.3.6.1.4.1.9.9.48.1.1.1.5.1":    MetricPoolUsedBytes32, // ciscoMemoryPoolUsed
		".1.3.6.1.4.1.9.9.48.1.1.1.6.1":    MetricPoolFreeBytes32, // ciscoMemoryPoolFree
		".1.3.6.1.4.1.9.9.91.1.1.1.1.4.2":  MetricTemperature,     // entSensorValue (CISCO-ENTITY-SENSOR-MIB)
	},

	// --- Juniper devices ---
	"juniper_mx960.json": {
		".1.3.6.1.4.1.2636.3.1.13.1.8.9.1.0.0":  MetricCPUPercent, // jnxOperatingCPU
		".1.3.6.1.4.1.2636.3.1.13.1.11.9.1.0.0": MetricMemUsedPct,
		".1.3.6.1.4.1.2636.3.1.13.1.7.9.1.0.0":  MetricTemperature, // jnxOperatingTemp
	},
	"juniper_mx240.json": {
		".1.3.6.1.4.1.2636.3.1.13.1.8.9.1.0.0":  MetricCPUPercent, // jnxOperatingCPU
		".1.3.6.1.4.1.2636.3.1.13.1.11.9.1.0.0": MetricMemUsedPct,
		".1.3.6.1.4.1.2636.3.1.13.1.7.9.1.0.0":  MetricTemperature, // jnxOperatingTemp
	},
	"juniper_mx10004.json": {
		".1.3.6.1.4.1.2636.3.1.13.1.8.9.1.0.0":  MetricCPUPercent, // jnxOperatingCPU
		".1.3.6.1.4.1.2636.3.1.13.1.11.9.1.0.0": MetricMemUsedPct,
		".1.3.6.1.4.1.2636.3.1.13.1.7.9.1.0.0":  MetricTemperature, // jnxOperatingTemp
		// The backup RE (9.2.0.0) serves static CPU, buffer and temperature
		// rows from the chassis model: one cycler per device would make it
		// mirror the master.
	},

	// --- Palo Alto ---
	// PAN-OS answers CPU in HOST-RESOURCES-MIB (hrProcessorLoad.1, the
	// management processor) and temperature only in ENTITY-SENSOR-MIB, which
	// the profile does not carry, so it serves no temperature.
	"palo_alto_pa3220.json": {
		".1.3.6.1.2.1.25.3.3.1.2.1": MetricCPUPercent, // hrProcessorLoad.1
	},

	// --- Fortinet ---
	"fortinet_fortigate_600e.json": {
		".1.3.6.1.4.1.12356.101.4.1.3.0": MetricCPUPercent, // fgSysCpuUsage
		".1.3.6.1.4.1.12356.101.4.1.4.0": MetricMemUsedPct, // fgSysMemUsage
		".1.3.6.1.4.1.12356.101.4.1.5.0": MetricMemTotal,   // fgSysMemCapacity
		// No temperature: fgHwSensorEntValue is a DisplayString whose meaning
		// comes from fgHwSensorEntName rows the profile does not carry.
	},

	// --- Huawei ---
	// hwEntityStateTable is indexed by entPhysicalIndex. The CPU, memory and
	// temperature columns answer on the MPU row (5) of the profile's
	// entPhysicalTable.
	"huawei_ne8000.json": {
		".1.3.6.1.4.1.2011.5.25.31.1.1.1.1.5.5":  MetricCPUPercent,  // hwEntityCpuUsage
		".1.3.6.1.4.1.2011.5.25.31.1.1.1.1.7.5":  MetricMemUsedPct,  // hwEntityMemUsage
		".1.3.6.1.4.1.2011.5.25.31.1.1.1.1.19.5": MetricMemTotalMB,  // hwEntityMemSizeMega
		".1.3.6.1.4.1.2011.5.25.31.1.1.1.1.11.5": MetricTemperature, // hwEntityTemperature
	},

	// --- Nokia ---
	// tmnxHwTemperature is indexed by {tmnxChassisIndex, tmnxHwIndex}; real
	// SR OS answers chassis 1, hwIndex 134217729 ("Slot 1").
	"nokia_7750_sr12.json": {
		".1.3.6.1.4.1.6527.3.1.2.1.1.1.0":                MetricCPUPercent,  // sgiCpuUsage
		".1.3.6.1.4.1.6527.3.1.2.1.1.9.0":                MetricMemUsed,     // sgiKbMemoryUsed
		".1.3.6.1.4.1.6527.3.1.2.1.1.10.0":               MetricMemFree,     // sgiKbMemoryAvailable, served as total minus used
		".1.3.6.1.4.1.6527.3.1.2.2.1.8.1.18.1.134217729": MetricTemperature, // tmnxHwTemperature
	},

	// --- Arista (uses standard Host Resources MIB) ---
	// No temperature: EOS reports it as entPhySensorValue, whose meaning comes
	// from entPhySensorType, Scale and Precision rows the profile does not ship.
	"arista_7280r3.json": {
		".1.3.6.1.2.1.25.3.3.1.2.1": MetricCPUPercent, // hrProcessorLoad.1
		".1.3.6.1.2.1.25.2.3.1.5.1": MetricHrStorageSize,
		".1.3.6.1.2.1.25.2.3.1.6.1": MetricHrStorageUsed,
	},

	// --- Check Point ---
	"check_point_15600.json": {
		".1.3.6.1.4.1.2620.1.6.7.2.4.0": MetricCPUPercent,      // procUsage
		".1.3.6.1.4.1.2620.1.6.7.4.3.0": MetricMemTotalBytes64, // memTotalReal64
		".1.3.6.1.4.1.2620.1.6.7.4.4.0": MetricMemUsedBytes64,  // memActiveReal64
		".1.3.6.1.4.1.2620.1.6.7.4.5.0": MetricMemFreeBytes64,  // memFreeReal64
		// No temperature: tempertureSensorValue is a DisplayString whose
		// meaning comes from tempertureSensorName rows the profile does not ship.
	},

	// --- SonicWall ---
	//
	// 8741 is SonicWALL, Inc.'s IANA PEN. The 8741.2.1.3 OIDs were 8714 until
	// nl6#588 — a DIGIT TRANSPOSITION, and 8714 is allocated to iNOC, Inc., an
	// unrelated company. It was live: findResponse(".1.3.6.1.4.1.8714.2.1.3.1.1.0")
	// answered a real CPU reading and all four were enumerated into every walk of
	// this device type, while the profile's own resource files used 8741
	// throughout, so one device served two vendors' arcs.
	// TestEveryCodeServedVendorOIDIsItsOwnVendorArc is what stops it recurring.
	//
	// The 8741.2.1.3 objects did not exist (snwlCommonModule defines only
	// snwlSys), so CPU now comes from SONICWALL-FIREWALL-IP-STATISTICS-MIB and
	// no temperature is served: no SonicWall MIB defines one.
	"sonicwall_nsa6700.json": {
		".1.3.6.1.4.1.8741.1.3.1.3.0": MetricCPUPercent, // sonicCurrentCPUUtil
		".1.3.6.1.4.1.8741.1.3.1.4.0": MetricMemUsedPct, // sonicCurrentRAMUtil
	},

	// --- Dell iDRAC ---
	// No CPU: IDRAC-MIB-SMIv2 defines no CPU utilisation.
	"dell_poweredge_r750.json": {
		".1.3.6.1.4.1.674.10892.5.4.700.20.1.6.1.1": MetricTemperatureTenths, // temperatureProbeReading.1.1, "CPU1 Temp"
		".1.3.6.1.2.1.25.2.3.1.5.1":                 MetricHrStorageSize,     // hrStorageSize (physical memory)
		".1.3.6.1.2.1.25.2.3.1.6.1":                 MetricHrStorageUsed,     // hrStorageUsed (physical memory)
	},

	// --- HPE iLO ---
	"hpe_proliant_dl380.json": {
		".1.3.6.1.4.1.232.11.2.3.1.1.3.0":  MetricCPUPercent,          // cpqHoCpuUtilFiveMin, unit 0 (the index starts at 0)
		".1.3.6.1.4.1.232.11.2.13.1.0":     MetricMemTotalMB,          // cpqHoPhysicalMemorySize
		".1.3.6.1.4.1.232.11.2.13.2.0":     MetricMemFreeMB,           // cpqHoPhysicalMemoryFree
		".1.3.6.1.2.1.25.2.3.1.5.1":        MetricHrStorageSize,       // hrStorageSize (physical memory)
		".1.3.6.1.2.1.25.2.3.1.6.1":        MetricHrStorageUsed,       // hrStorageUsed (physical memory)
		".1.3.6.1.2.1.25.2.3.1.5.3":        MetricHrVirtualMemorySize, // hrStorageSize (virtual memory)
		".1.3.6.1.2.1.25.2.3.1.6.3":        MetricHrVirtualMemoryUsed, // hrStorageUsed (virtual memory)
		".1.3.6.1.4.1.232.6.2.6.8.1.4.0.1": MetricTemperature,         // cpqHeTemperatureCelsius
	},

	// --- IBM Power ---
	// The profile runs AIX, whose agent answers CPU in HOST-RESOURCES-MIB. No
	// IBM MIB defines the 2.6.220 arc, so no temperature is served.
	"ibm_power_s922.json": {
		".1.3.6.1.2.1.25.3.3.1.2.1": MetricCPUPercent, // hrProcessorLoad.1
	},

	// --- NEC ---
	"nec_ix3315.json": {
		".1.3.6.1.4.1.119.2.3.84.2.5.3.0": MetricCPUPercent,       // picoSchedRtUtl1Min: the engine moves once a minute
		".1.3.6.1.4.1.119.2.3.84.2.6.1.0": MetricPoolTotalBytes32, // picoHeapSize, modelled as the box's memory capped at 2^32-1 bytes
		".1.3.6.1.4.1.119.2.3.84.2.6.2.0": MetricMemUsedPct,       // picoHeapUtil
		".1.3.6.1.4.1.119.2.3.84.2.1.1.0": MetricTemperature,      // picoCelsius
	},

	// --- Extreme ---
	// VOSS implements RAPID-CITY-MIB under the Avaya/Nortel PEN 2272, not the
	// ExtremeXOS MIBs under 1916. Older VOSS releases on the VSP 4450 answer
	// sysObjectID 2272.206 (capture voss_4450gsx-pwr). VOSS 8.x and later answer
	// under 1916.2 (voss_xa1440 at 8.2, voss_7520 at 9.0.4). The profile models
	// 8.10.1.0, so its identity stays under 1916.2 and only these object names
	// sit under 2272. voss_7520 and voss_xa1440 answer rcKhiSlotPerfTable at
	// slot 1. voss_4900 answers the temperature sensor naming (sensor 1, "CPU").
	"extreme_vsp4450.json": {
		".1.3.6.1.4.1.2272.1.85.10.1.1.3.1":   MetricCPUPercent,  // rcKhiSlotCpu5MinAve, slot 1
		".1.3.6.1.4.1.2272.1.85.10.1.1.6.1":   MetricMemUsed,     // rcKhiSlotMemUsed, KB
		".1.3.6.1.4.1.2272.1.85.10.1.1.7.1":   MetricMemFree,     // rcKhiSlotMemFree, KB
		".1.3.6.1.4.1.2272.1.101.1.1.2.1.3.1": MetricTemperature, // rcVossSystemTemperatureTemperature, sensor 1
	},

	// --- D-Link ---
	// Five real captures answer agentDRAMutilization at unit 1.
	// agentDRAMutilizationTotalDRAM shares the table's INDEX, so it sits on the
	// same row.
	"dlink_dgs3630.json": {
		".1.3.6.1.4.1.171.12.1.1.6.1.0":    MetricCPUPercent,  // agentCPUutilizationIn5sec
		".1.3.6.1.4.1.171.12.1.1.9.1.2.1":  MetricMemTotal,    // agentDRAMutilizationTotalDRAM, unit 1
		".1.3.6.1.4.1.171.12.1.1.9.1.4.1":  MetricMemUsedPct,  // agentDRAMutilization, unit 1
		".1.3.6.1.4.1.171.12.11.1.8.1.2.1": MetricTemperature, // swTemperatureCurrent, unit 1, Celsius as real DGS switches answer
	},
}

// nvidiaGPUMetricPrefix is the per-GPU dynamic metric branch of the NVIDIA
// telemetry arc. This one string drives 64 OIDs per device (8 metrics x 8 GPUs)
// on all three nvidia_* profiles, so a second literal for the same branch would
// be a second thing to drift. The static half of the arc lives in the nvidia_*
// resource JSON; nothing in Go carries it.
//
// 1.3.6.1.4.1.5703 is NVIDIA Corporation's IANA-registered PEN. nl6#576 re-homed
// the arc here from 1.3.6.1.4.1.53246, which IANA allocates to Mailteck, S.A. —
// an unrelated company a collector would have resolved a simulated DGX as. Every
// sub-identifier below the PEN was preserved exactly.
//
// The objects BELOW the PEN remain nl6's own invention: NVIDIA publishes no SNMP
// GPU MIB, so there is nothing to converge on and nothing here resolves against a
// real one. That is recorded in the resource parts' _comment as well, because the
// re-homing makes the fabrication attributable to NVIDIA where before it was
// unattributed.
const nvidiaGPUMetricPrefix = ".1.3.6.1.4.1.5703.1.1.1.1"

// nvidiaGPUOIDs builds per-GPU dynamic metric OID mappings for NVIDIA DCGM devices.
// OID schema: nvidiaGPUMetricPrefix.{metric}.{gpuIndex}
//
//	metric 5=GPUUtil, 6=GPUMemUsed, 7=GPUMemTotal, 8=GPUTemp,
//	9=GPUPower, 10=GPUFanSpeed, 11=GPUClockSM, 12=GPUClockMem
//	gpuIndex 0-7
func nvidiaGPUOIDs(gpuCount int) map[string]MetricOIDType {
	metrics := []struct {
		suffix int
		typ    MetricOIDType
	}{
		{5, MetricGPUUtil},
		{6, MetricGPUMemUsed},
		{7, MetricGPUMemTotal},
		{8, MetricGPUTemp},
		{9, MetricGPUPower},
		{10, MetricGPUFanSpeed},
		{11, MetricGPUClockSM},
		{12, MetricGPUClockMem},
	}
	m := make(map[string]MetricOIDType, gpuCount*len(metrics))
	for gpu := 0; gpu < gpuCount; gpu++ {
		for _, mt := range metrics {
			oid := fmt.Sprintf("%s.%d.%d", nvidiaGPUMetricPrefix, mt.suffix, gpu)
			m[oid] = mt.typ
		}
	}
	// Also include host-level CPU/memory/temperature via standard Host Resources MIB
	m[".1.3.6.1.2.1.25.3.3.1.2.1"] = MetricCPUPercent
	m[".1.3.6.1.2.1.25.2.3.1.5.1"] = MetricHrStorageSize
	m[".1.3.6.1.2.1.25.2.3.1.6.1"] = MetricHrStorageUsed
	m[hrMemorySizeOID] = MetricHrMemorySize
	return m
}

func init() {
	vendorOIDs["nvidia_dgx_a100.json"] = nvidiaGPUOIDs(8)
	vendorOIDs["nvidia_dgx_h100.json"] = nvidiaGPUOIDs(8)
	vendorOIDs["nvidia_hgx_h200.json"] = nvidiaGPUOIDs(8)
}

// GetMetricOIDs returns the OID-to-metric-type mapping for a device type.
// Returns nil if the device type has no dynamic metric OIDs.
func GetMetricOIDs(resourceFile string) map[string]MetricOIDType {
	if m, ok := vendorOIDs[resourceFile]; ok {
		return m
	}
	return nil
}

// cachedSortedMetricOIDs stores pre-sorted metric OID slices per device type.
// Computed once at init time to avoid repeated allocation and O(n²) sorting.
var cachedSortedMetricOIDs = map[string][]string{}

func init() {
	for resourceFile, m := range vendorOIDs {
		oids := make([]string, 0, len(m))
		for oid := range m {
			oids = append(oids, oid)
		}
		// Sort OIDs using bubble sort (small slices, done once at startup)
		for i := 0; i < len(oids); i++ {
			for j := i + 1; j < len(oids); j++ {
				if compareOIDs(oids[i], oids[j]) > 0 {
					oids[i], oids[j] = oids[j], oids[i]
				}
			}
		}
		cachedSortedMetricOIDs[resourceFile] = oids
	}
}

// GetSortedMetricOIDs returns a pre-sorted list of metric OID strings
// for a given device type. The result is cached at init time.
func GetSortedMetricOIDs(resourceFile string) []string {
	return cachedSortedMetricOIDs[resourceFile]
}

// The hrStorage row 1 columns the metric engine serves on the profiles that map
// them (nl6#1056).
const (
	hrStorageAllocUnits1OID = ".1.3.6.1.2.1.25.2.3.1.4.1"
	hrStorageSize1OID       = ".1.3.6.1.2.1.25.2.3.1.5.1"
	hrStorageUsed1OID       = ".1.3.6.1.2.1.25.2.3.1.6.1"
)

// The hrStorage row 3 columns, the virtual memory row, the metric engine serves
// on the profiles that carry swap.
const (
	hrStorageAllocUnits3OID = ".1.3.6.1.2.1.25.2.3.1.4.3"
	hrStorageSize3OID       = ".1.3.6.1.2.1.25.2.3.1.5.3"
	hrStorageUsed3OID       = ".1.3.6.1.2.1.25.2.3.1.6.3"
)

// hrMemorySizeOID is HOST-RESOURCES-MIB hrMemorySize.0, in KBytes (nl6#1088).
const hrMemorySizeOID = ".1.3.6.1.2.1.25.2.2.0"

// defaultHrStorageUnits is the HOST-RESOURCES KBytes unit, used when a profile
// ships no hrStorageAllocationUnits for the row it serves. Every shipped
// profile that serves an engine-owned hrStorage row ships its units, so this
// applies to custom profiles.
const defaultHrStorageUnits = 1024

// hrStorageAllocationUnits reads the hrStorageAllocationUnits instance unitsOID
// (row 1 or row 3) from the profile's own resources: a positive integer, else
// defaultHrStorageUnits. A row that is present but not a positive integer also
// falls back, silently: the column is untyped, so no load rule refuses such a
// value, and the row a collector reads is then wrong whatever the engine does.
// Resolved once per device, so the engine and the row cannot drift. No units
// field on DeviceProfile, deliberately: it would be a second source.
func hrStorageAllocationUnits(res *DeviceResources, unitsOID string) int64 {
	if res == nil || res.oidIndex == nil {
		return defaultHrStorageUnits
	}
	v, ok := res.oidIndex.Load(unitsOID)
	if !ok {
		return defaultHrStorageUnits
	}
	s, _ := v.(string)
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return defaultHrStorageUnits
	}
	return n
}

// kbInStorageUnits converts kb kilobytes to a count of units-byte blocks,
// rounded down, as hrStorageSize and hrStorageUsed express them. Zero units
// (a fixture that never resolved them) means defaultHrStorageUnits.
//
// Both objects are Integer32 (0..2147483647), so a count above the range is
// clamped to its top. That happens when the units are too small for the
// memory: a 2 TiB host counted in the 1024 fallback is 2147483648 blocks.
// A clamped size and used pair is not a utilisation: once both are over the
// range they are equal, and a collector reads the storage as full.
func kbInStorageUnits(kb, units int64) string {
	if units <= 0 {
		units = defaultHrStorageUnits
	}
	blocks := kb * 1024 / units
	if blocks > math.MaxInt32 {
		blocks = math.MaxInt32
	}
	return strconv.FormatInt(blocks, 10)
}

// kbytesClamped serves kb as a HOST-RESOURCES KBytes value, whose SYNTAX is
// Integer32 (0..2147483647). A value above the range is clamped to its top,
// so a 2 TiB host (2147483648 KB) reports 1 KiB less than it has.
//
// The clamp is nl6's own choice, not a copy of a real agent: net-snmp does not
// clamp. handle_memsize in agent/mibgroup/host/hr_storage.c computes the value
// in a signed int, so at 2^31 KB it would overflow and send a negative number.
// A real host rarely gets there, since the value comes from MemTotal in
// /proc/meminfo, which sits a little below the installed RAM.
func kbytesClamped(kb int64) string {
	if kb > math.MaxInt32 {
		kb = math.MaxInt32
	}
	return strconv.FormatInt(kb, 10)
}
