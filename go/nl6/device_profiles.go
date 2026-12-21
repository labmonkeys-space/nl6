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

// DeviceProfile defines CPU/memory/temperature metric parameters for a device category.
type DeviceProfile struct {
	CPUBaseMin  int             // Minimum base CPU% (e.g., 10)
	CPUBaseMax  int             // Maximum base CPU% (e.g., 40)
	CPUSpike    int             // Max amplitude of sine wave spikes
	MemTotalKB  int64           // Total memory in KB
	MemBaseMin  int             // Minimum base memory utilization %
	MemBaseMax  int             // Maximum base memory utilization %
	MemVariance int             // Memory fluctuation range %
	SwapKB      int64           // Swap space in KB, 0 = none
	SwapUsedKB  int64           // Swap in use in KB (constant)
	TempBaseMin int             // Minimum base temperature in Celsius
	TempBaseMax int             // Maximum base temperature in Celsius
	TempSpike   int             // Max amplitude of temperature spikes
	GPU         *GPUProfile     // Non-nil for GPU server devices
	Optical     *OpticalProfile // Non-nil for coherent optical transport devices
}

// OpticalProfile marks a device type as coherent optical transport and
// carries its per-channel value-engine parameters. Non-nil is the
// canonical "this is an optical device" test, mirroring how GPUProfile
// marks a DCGM device.
//
// Deliberately minimal here: this PR establishes the device type only.
// The analytic value engine and its health bands land with the optical
// cycler.
type OpticalProfile struct {
	// ChannelCount is the number of coherent modems (optical channels)
	// the platform ships. Used to sanity-check the loaded OCH inventory.
	ChannelCount int
}

// GPUProfile defines per-GPU metric generation parameters for NVIDIA DCGM devices.
type GPUProfile struct {
	GPUCount        int   // Number of GPUs (e.g., 8 for DGX/HGX)
	VRAMPerGPUMB    int64 // VRAM per GPU in MB
	GPUUtilMin      int   // Min GPU utilization %
	GPUUtilMax      int   // Max GPU utilization %
	GPUUtilSpike    int   // Utilization spike amplitude
	GPUTempMin      int   // Min GPU temperature (Celsius)
	GPUTempMax      int   // Max GPU temperature (Celsius)
	GPUTempSpike    int   // Temperature spike amplitude
	GPUPowerMin     int   // Min power draw (Watts)
	GPUPowerMax     int   // Max power draw (Watts)
	GPUPowerSpike   int   // Power spike amplitude
	GPUClockSMBase  int   // Base SM clock (MHz)
	GPUClockMemBase int   // Base memory clock (MHz)
}

var profileCoreRouter = DeviceProfile{
	CPUBaseMin: 15, CPUBaseMax: 45, CPUSpike: 20,
	MemTotalKB: 16 * 1024 * 1024, // 16 GB
	MemBaseMin: 50, MemBaseMax: 80, MemVariance: 10,
	TempBaseMin: 38, TempBaseMax: 52, TempSpike: 6,
}

var profileEdgeRouter = DeviceProfile{
	CPUBaseMin: 10, CPUBaseMax: 35, CPUSpike: 18,
	MemTotalKB: 8 * 1024 * 1024, // 8 GB
	MemBaseMin: 40, MemBaseMax: 70, MemVariance: 10,
	TempBaseMin: 32, TempBaseMax: 44, TempSpike: 5,
}

var profileDCSwitch = DeviceProfile{
	CPUBaseMin: 8, CPUBaseMax: 30, CPUSpike: 15,
	MemTotalKB: 16 * 1024 * 1024, // 16 GB
	MemBaseMin: 45, MemBaseMax: 75, MemVariance: 8,
	TempBaseMin: 28, TempBaseMax: 40, TempSpike: 4,
}

var profileCampusSwitch = DeviceProfile{
	CPUBaseMin: 5, CPUBaseMax: 25, CPUSpike: 12,
	MemTotalKB: 4 * 1024 * 1024, // 4 GB
	MemBaseMin: 35, MemBaseMax: 65, MemVariance: 8,
	TempBaseMin: 26, TempBaseMax: 38, TempSpike: 4,
}

var profileFirewall = DeviceProfile{
	CPUBaseMin: 25, CPUBaseMax: 60, CPUSpike: 25,
	MemTotalKB: 8 * 1024 * 1024, // 8 GB
	MemBaseMin: 55, MemBaseMax: 85, MemVariance: 10,
	TempBaseMin: 36, TempBaseMax: 54, TempSpike: 7,
}

var profileServer = DeviceProfile{
	CPUBaseMin: 20, CPUBaseMax: 50, CPUSpike: 22,
	MemTotalKB: 32 * 1024 * 1024, // 32 GB
	MemBaseMin: 50, MemBaseMax: 80, MemVariance: 10,
	TempBaseMin: 30, TempBaseMax: 55, TempSpike: 8,
}

// profileOpticalTransport describes a 1RU coherent optical transport
// platform (Ciena Waveserver 5 class): a small embedded control-plane
// CPU, modest RAM, and a warm chassis driven by the DSP/modem rather
// than by packet forwarding load.
//
// NOTE: the CPU / memory / temperature bands below are NOT currently
// served over SNMP, and that is deliberate rather than an oversight.
// Ciena's published Waveserver MIB set (CIENA-WS-{MIB,SYSTEM,PM,PORT,
// ALARM,NOTIFICATION}) defines no CPU, memory or temperature objects at
// all — the only utilization objects are per-port LinkUtilization
// counters — so there is no vendor OID to map without inventing one, and
// an invented OID is exactly the kind of value a monitoring team would
// build on and then not find on real hardware. This type is therefore
// the one device that answers no host-metric OID; the bands are retained
// because DeviceProfile requires them and they will drive non-SNMP
// surfaces. Recorded as a documented divergence.
var profileOpticalTransport = DeviceProfile{
	CPUBaseMin: 8, CPUBaseMax: 28, CPUSpike: 12,
	MemTotalKB: 8 * 1024 * 1024, // 8 GB
	MemBaseMin: 40, MemBaseMax: 65, MemVariance: 8,
	TempBaseMin: 40, TempBaseMax: 58, TempSpike: 6,
	Optical: &OpticalProfile{
		ChannelCount: 2, // two WaveLogic 5 Extreme modems
	},
}

// GPU server profiles
var profileGPUServerA100 = DeviceProfile{
	CPUBaseMin: 20, CPUBaseMax: 55, CPUSpike: 25,
	// DGX A100 640GB, whose GPUs are the A100-SXM4-80GB this profile serves:
	// "2 TB (Factory ship config)",
	// https://docs.nvidia.com/dgx/dgxa100-user-guide/introduction-to-dgxa100.html
	MemTotalKB: 2 * 1024 * 1024 * 1024,
	MemBaseMin: 40, MemBaseMax: 75, MemVariance: 12,
	TempBaseMin: 32, TempBaseMax: 48, TempSpike: 6,
	GPU: &GPUProfile{
		GPUCount: 8, VRAMPerGPUMB: 81920,
		GPUUtilMin: 15, GPUUtilMax: 85, GPUUtilSpike: 30,
		GPUTempMin: 35, GPUTempMax: 75, GPUTempSpike: 12,
		GPUPowerMin: 100, GPUPowerMax: 400, GPUPowerSpike: 80,
		GPUClockSMBase: 1410, GPUClockMemBase: 1512,
	},
}

var profileGPUServerH100 = DeviceProfile{
	CPUBaseMin: 25, CPUBaseMax: 60, CPUSpike: 28,
	// DGX H100: "System memory (DIMM) | 2 TB using 32 x DIMMs",
	// https://docs.nvidia.com/dgx/dgxh100-user-guide/introduction-to-dgxh100.html
	MemTotalKB: 2 * 1024 * 1024 * 1024,
	MemBaseMin: 45, MemBaseMax: 80, MemVariance: 12,
	TempBaseMin: 34, TempBaseMax: 50, TempSpike: 7,
	GPU: &GPUProfile{
		GPUCount: 8, VRAMPerGPUMB: 81920,
		GPUUtilMin: 20, GPUUtilMax: 90, GPUUtilSpike: 30,
		GPUTempMin: 35, GPUTempMax: 80, GPUTempSpike: 14,
		GPUPowerMin: 150, GPUPowerMax: 700, GPUPowerSpike: 120,
		GPUClockSMBase: 1980, GPUClockMemBase: 2619,
	},
}

var profileGPUServerH200 = DeviceProfile{
	CPUBaseMin: 25, CPUBaseMax: 60, CPUSpike: 28,
	MemTotalKB: 2 * 1024 * 1024 * 1024, // 2 TB system RAM
	MemBaseMin: 45, MemBaseMax: 80, MemVariance: 12,
	TempBaseMin: 34, TempBaseMax: 50, TempSpike: 7,
	GPU: &GPUProfile{
		GPUCount: 8, VRAMPerGPUMB: 144384,
		GPUUtilMin: 20, GPUUtilMax: 90, GPUUtilSpike: 30,
		GPUTempMin: 35, GPUTempMax: 78, GPUTempSpike: 13,
		GPUPowerMin: 150, GPUPowerMax: 700, GPUPowerSpike: 120,
		GPUClockSMBase: 1980, GPUClockMemBase: 2619,
	},
}

// GiB is one gibibyte in KB, the unit of MemTotalKB.
const GiB int64 = 1024 * 1024

// withMemTotal returns a copy of p with MemTotalKB set to kb. A profile uses it
// to serve its own model's memory size on top of its category's baseline.
func withMemTotal(p DeviceProfile, kb int64) DeviceProfile {
	p.MemTotalKB = kb
	return p
}

// withSwap returns a copy of p with totalKB of swap space, usedKB of it in use.
// The engine adds both to the memory size and use it serves as hrStorage row
// 3, the virtual memory row, so only a profile that ships that row sets it.
func withSwap(p DeviceProfile, totalKB, usedKB int64) DeviceProfile {
	p.SwapKB = totalKB
	p.SwapUsedKB = usedKB
	return p
}

// deviceProfileMap maps resource file names to their device profiles.
//
// Each entry carries the physical memory of the exact model the profile names
// (sysDescr, entPhysicalModelName), with the vendor page it was read from. On
// a modular chassis that is the route processor or supervisor the profile
// names. Where no opened source gives the size, the category default is kept
// and the comment says so. Operator-supplied profiles are not in this map and keep
// the edge-router default.
var deviceProfileMap = map[string]DeviceProfile{
	// Core Routers

	// A9K-RSP880-TR: "16-GB Error-Correcting Code (ECC)-protected DRAM", Table 3,
	// https://www.cisco.com/c/en/us/products/collateral/routers/asr-9000-series-aggregation-services-routers/datasheet-c78-733763.html
	"asr9k.json": withMemTotal(profileCoreRouter, 16*GiB),
	// A99-RP-F: "RP CPU memory | SDRAM DDR4 – 32GB", Table 2,
	// https://www.cisco.com/c/en/us/products/collateral/routers/asr-9000-series-aggregation-services-routers/datasheet-c78-744663.html
	"cisco_asr9902.json": withMemTotal(profileCoreRouter, 32*GiB),
	// The shipped CLI names "CRS-X-RP", which is not a Cisco part, and the CRS-X
	// requires the PRP: "For the Cisco CRS-X, the PRP is required instead of the
	// RP", whose base memory is "Three 2GB DDR3 DIMMs, for a total of 6GB",
	// Cisco CRS 16-Slot LCC Enhanced Router System Description, Route Processor,
	// https://www.cisco.com/c/en/us/td/docs/routers/crs/ec/system/description/lccecsysdescbook/lccecsysdescrp.html
	// The base CRS-16-PRP-6G: "6 GB or 12 GB of ECC protected DDR3 route
	// memory (not upgradable)", PRP data sheet Table 1,
	// https://www.cisco.com/c/en/us/products/collateral/routers/carrier-routing-system/data_sheet_c78-659773.html
	"cisco_crs_x.json": withMemTotal(profileCoreRouter, 6*GiB),
	// No opened source gives the size, category default kept. The profile
	// names no MPU board, and no opened source shows an NE8000 X8 MPU at the
	// shipped CLI's 32768 M bytes: the NetEngine 8000 X hardware guide
	// (EDOC1100264768) did not open.
	"huawei_ne8000.json": profileCoreRouter,
	// No opened source gives the size, category default kept. The profile
	// names no CPM, and no opened source shows a 7750 SR-12 CPM at the shipped
	// CLI's 4194304 kB: the 7750 SR data sheets give no CPM memory size.
	"nokia_7750_sr12.json": profileCoreRouter,
	// No public source opened, category default kept. The profile names no
	// routing engine, and MX960 REs differ in memory.
	"juniper_mx960.json": profileCoreRouter,
	// JNP10K-RE1: "JNP10K-RE1, 64 gigabytes of memory", MX10004 System Overview,
	// https://networkingdocs.hpe.com/documentation/us/en/hardware/mx10004/topics/topic-map/mx10004-system-overview.html
	"juniper_mx10004.json": withMemTotal(profileCoreRouter, 64*GiB),

	// Edge Routers

	// RE-S-2000-4096 (named in the shipped CLI): "4096 MB", Table 1,
	// https://networkingdocs.hpe.com/documentation/en_US/release-independent/junos/topics/reference/specifications/routing-engine-m-mx-t-series-specifications-by-model.html
	"juniper_mx240.json": withMemTotal(profileEdgeRouter, 4*GiB),
	// IX3315: "DRAM 4GB", https://jpn.nec.com/univerge/ix/Spec/hw-spec-ix3000.html
	"nec_ix3315.json": withMemTotal(profileEdgeRouter, 4*GiB),
	// WS-C2960X-24TS-L is LAN Base (Table 27): "DRAM 512 MB for LAN Base and
	// 256 MB for LAN Lite", Table 12,
	// https://www.cisco.com/c/en/us/products/collateral/switches/catalyst-2960-x-series-switches/datasheet_c78-728232.html
	"cisco_ios.json": withMemTotal(profileEdgeRouter, GiB/2),
	// No source gives the size, category default kept. The profile models a
	// virtual router, whose memory is whatever its VM is given.
	"6wind_vrouter.json": profileEdgeRouter,

	// Data Center Switches

	// N9K-SUP-A and N9K-SUP-A+: "16GB" DRAM, Table 3,
	// https://www.cisco.com/c/en/us/products/collateral/switches/nexus-9000-series-switches/datasheet-c78-729404.html
	// The profile names no supervisor; its CLI total (16401408 kB) is the
	// 16 GB supervisor, which is the category default.
	"cisco_nexus_9500.json": profileDCSwitch,
	// DCS-7280CR3-32P4-M: the ordering table defines -M as "expn mem", and the
	// 7280CR3-32P4 system memory row reads "8 GB (64 GB optional)",
	// https://www.arista.com/assets/data/pdf/Datasheets/7280R3-Data-Sheet.pdf
	"arista_7280r3.json": withMemTotal(profileDCSwitch, 64*GiB),

	// Campus Switches

	// C9500-48Y4C (UADP 3.0 column): "DRAM 16 GB", Table 16,
	// https://www.cisco.com/c/en/us/products/collateral/switches/catalyst-9500-series-switches/nb-06-cat9500-ser-data-sheet-cte-en.pdf
	"cisco_catalyst_9500.json": withMemTotal(profileCampusSwitch, 16*GiB),
	// VSP 4450GSX-PWR+: "Switch configured with 2GB of 800 DDR3 DRAM",
	// Extreme Networks VSP 4000 data sheet, copy opened at
	// https://media.distrelec.com/Web/Downloads/_t/ds/EN_VSP4000_eng_tds.pdf
	"extreme_vsp4450.json": withMemTotal(profileCampusSwitch, 2*GiB),
	// DGS-3630-52TC: "Оперативная память 1 ГБ", D-Link Russia,
	// https://www.dlink.ru/ru/products/1/2165.html
	"dlink_dgs3630.json": withMemTotal(profileCampusSwitch, GiB),

	// Firewalls

	// PA-3220: "PA-3200 series firewall appliance has 16 GB of physical memory",
	// https://knowledgebase.paloaltonetworks.com/KCSArticleDetail?id=kA10g000000PLOvCAO
	"palo_alto_pa3220.json": withMemTotal(profileFirewall, 16*GiB),
	// No opened source gives the size, category default kept. The FortiGate
	// 600E data sheet states no memory size.
	"fortinet_fortigate_600e.json": profileFirewall,
	// No opened source gives the size, category default kept. The Gen 7 NSa
	// data sheet states no memory size.
	"sonicwall_nsa6700.json": profileFirewall,
	// 15600 base configuration: "16GB RAM" (16, 32 and 64 GB options),
	// https://www.checkpoint.com/downloads/products/15600-security-gateway-datasheet.pdf
	"check_point_15600.json": withMemTotal(profileFirewall, 16*GiB),

	// Servers / BMC. Build-to-order: the configuration the shipped CLI states,
	// as a power of two, inside the model's supported range.

	// PowerEdge R750: CLI free -h 125Gi; 32 DIMM slots, up to 8x 256 GB LRDIMM
	// per CPU, https://i.dell.com/sites/csdocuments/product_docs/en/poweredge-r750-technical-guide.pdf
	"dell_poweredge_r750.json": withMemTotal(profileServer, 128*GiB),
	// ProLiant DL380 Gen10: CLI free -h 64Gi; "Maximum capacity 3.0 TB",
	// https://assets.ext.hpe.com/is/content/hpedam/a00008180enus
	// Swap as the CLI prints it: free -h 2.0Gi total, 1.5Gi used; top
	// 2048.0 MiB total, 1536.0 MiB used.
	"hpe_proliant_dl380.json": withSwap(withMemTotal(profileServer, 64*GiB), 2*GiB, 3*GiB/2),
	// Power S922: CLI prtconf 128 GB; "a maximum system memory of 4096 GB",
	// https://www.redbooks.ibm.com/redpapers/pdfs/redp5497.pdf
	"ibm_power_s922.json": withMemTotal(profileServer, 128*GiB),
	// Generic Linux host, no vendor model: the CLI's free -h 125Gi and top
	// 128000 MiB, as 128 GiB.
	"linux_server.json": withMemTotal(profileServer, 128*GiB),

	// NVIDIA GPU Servers

	// Memory size and its source: profileGPUServerA100.
	"nvidia_dgx_a100.json": profileGPUServerA100,
	// Memory size and its source: profileGPUServerH100.
	"nvidia_dgx_h100.json": profileGPUServerH100,
	// No public source opened, category default kept. HGX H200 is a baseboard;
	// the host's memory is the server vendor's.
	"nvidia_hgx_h200.json": profileGPUServerH200,

	// Optical Transport

	// No opened source gives the size, category default kept. The Waveserver 5
	// data sheet states no control-processor memory.
	"ciena_waveserver5.json": profileOpticalTransport,

	// Storage Systems. Each keeps the edge-router profile it fell back to
	// before it had an entry, apart from memory.

	// No public source opened, category default kept. The profile names no
	// product, only an S3-compatible gateway.
	"aws_s3_storage.json": profileEdgeRouter,
	// No opened source gives the size, category default kept. Pure publishes
	// no controller memory for the FlashArray//X70 R3.
	"pure_storage_flasharray.json": profileEdgeRouter,
	// NetApp ONTAP 9.12.1, no controller model named: the CLI's "RAM: 512 GB".
	"netapp_ontap.json": withMemTotal(profileEdgeRouter, 512*GiB),
	// Unity 400: "Memory per SP | 24 GB | 48 GB | 64 GB | 128 GB" (300, 400,
	// 500, 600). One SP is one host, so a poll sees one SP's 48 GB.
	// https://www.dell.com/support/manuals/en-us/unity-family/unity_p_unity_platforms_hardware_information_specs/description?guid=guid-f09d5212-91e7-46dc-bfe8-79e65ff61836&lang=en-us
	"dell_emc_unity.json": withMemTotal(profileEdgeRouter, 48*GiB),
}

// IsOpticalDeviceType reports whether a resource file names a coherent
// optical transport device type. Backed by the device profile so the
// profile map stays the single source of truth.
func IsOpticalDeviceType(resourceFile string) bool {
	// Keyed on the canonical name so the optical create gate, which runs
	// before validateResourceFilename, gives a bare slug the type's verdict
	// rather than a capability one (the resourceFileKey rule).
	p, ok := deviceProfileMap[resourceFileKey(resourceFile)]
	return ok && p.Optical != nil
}

// OpticalProfileFor returns the optical profile for a resource file, or
// nil when the type is not optical.
func OpticalProfileFor(resourceFile string) *OpticalProfile {
	p, ok := deviceProfileMap[resourceFile]
	if !ok {
		return nil
	}
	return p.Optical
}

// GetDeviceProfile returns the metric profile for a given resource file.
// Falls back to edge router profile if the file is unknown.
func GetDeviceProfile(resourceFile string) DeviceProfile {
	if p, ok := deviceProfileMap[resourceFile]; ok {
		return p
	}
	return profileEdgeRouter
}
