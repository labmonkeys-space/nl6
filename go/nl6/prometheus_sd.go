/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"sort"
	"strconv"
)

// Prometheus HTTP service discovery (http_sd_configs). The body is a derived
// view over the live device map, like the DNS zone: no flag, no subsystem, no
// per-device state. Targets are SNMP agents for snmp_exporter's
// __param_target relabel pattern; nl6 devices serve no /metrics themselves.

// promSDDevice is the only input the SD body is built from. Its field set is
// the credential boundary: an SD body is logged and cached by Prometheus, so
// nothing secret may be added here (pinned by TestPromSDDevice_FieldSetIsExact).
type promSDDevice struct {
	IP           string
	SNMPPort     int
	ResourceFile string
	DeviceType   string
	SysName      string
}

type promSDTargetGroup struct {
	Targets []string          `json:"targets"`
	Labels  map[string]string `json:"labels"`
}

// runningDevice is the identity a running device reports, copied under the
// manager's read lock, plus the device pointer.
type runningDevice struct {
	dev          *DeviceSimulator
	ip           net.IP
	snmpPort     int
	sysName      string // the live name when one is cached
	sysLocation  string // the live location when one is cached
	resourceFile string // never empty: a device created with none reports the startup default
	deviceType   string
}

// runningDevices returns every running device in ascending numeric IP order.
// The identity fields are copies, safe to use without the lock. Of the device
// pointer, read only state that is atomic or set once at creation (the
// resources, the metrics cycler and the interface state): DeleteDevice writes
// running and the identity fields under sm.mu. Stopped devices are left out.
func (sm *SimulatorManager) runningDevices() []runningDevice {
	sm.mu.RLock()
	// A device created with no resource file (the -auto-start-ip batch) serves
	// the startup default profile. defaultResourceKey names it; it is empty
	// only when the compiled-in asr9k default was synthesised.
	defaultRF := sm.defaultResourceKey
	if defaultRF == "" {
		defaultRF = defaultResourceFile
	}
	out := make([]runningDevice, 0, len(sm.devices))
	for _, d := range sm.devices {
		if !d.running {
			continue
		}
		name := d.sysName
		if v, ok := d.cachedSysName.Load().(string); ok && v != "" {
			name = v
		}
		loc := d.sysLocation
		if v, ok := d.cachedSysLocation.Load().(string); ok && v != "" {
			loc = v
		}
		rf := d.resourceFile
		if rf == "" {
			rf = defaultRF
		}
		out = append(out, runningDevice{
			dev:          d,
			ip:           d.IP,
			snmpPort:     d.SNMPPort,
			sysName:      name,
			sysLocation:  loc,
			resourceFile: rf,
			deviceType:   getDeviceTypeFromResourceFile(rf),
		})
	}
	sm.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return bytes.Compare(out[i].ip.To16(), out[j].ip.To16()) < 0
	})
	return out
}

// promSDDevices snapshots the running devices for the SD body.
// Stopped devices are left out: listing them would only produce scrape errors.
func (sm *SimulatorManager) promSDDevices() []promSDDevice {
	running := sm.runningDevices()
	out := make([]promSDDevice, 0, len(running))
	for _, r := range running {
		out = append(out, promSDDevice{
			IP:           r.ip.String(),
			SNMPPort:     r.snmpPort,
			ResourceFile: r.resourceFile,
			DeviceType:   r.deviceType,
			SysName:      r.sysName,
		})
	}
	return out
}

// buildPrometheusSDTargets returns one target group per device, sorted by IP
// numerically. The target is the bare IP on port 161 and ip:port otherwise;
// snmp_exporter accepts both. Labels are __meta_* so Prometheus drops them
// after relabeling unless the operator keeps them. No snmp_exporter module is
// chosen here: the operator maps __meta_nl6_resource to __param_module.
func buildPrometheusSDTargets(devices []promSDDevice) []promSDTargetGroup {
	sort.Slice(devices, func(i, j int) bool {
		return bytes.Compare(net.ParseIP(devices[i].IP).To16(), net.ParseIP(devices[j].IP).To16()) < 0
	})
	groups := make([]promSDTargetGroup, 0, len(devices))
	for _, d := range devices {
		port := strconv.Itoa(d.SNMPPort)
		target := d.IP
		if d.SNMPPort != 161 {
			target = net.JoinHostPort(d.IP, port)
		}
		groups = append(groups, promSDTargetGroup{
			Targets: []string{target},
			Labels: map[string]string{
				"__meta_nl6_resource":    resourceDirName(d.ResourceFile),
				"__meta_nl6_device_type": d.DeviceType,
				"__meta_nl6_sys_name":    d.SysName,
				"__meta_nl6_snmp_port":   port,
			},
		})
	}
	return groups
}

func prometheusSDHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(buildPrometheusSDTargets(manager.promSDDevices()))
}
