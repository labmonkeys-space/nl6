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
	"time"
)

// Fleet state snapshot: a read-only view of every running device, its
// interfaces with their admin and oper status, and the topology links. A test
// author reads it next to the send journal, so if_name is the name the journal
// rows use for the same interface. The body carries no credentials; its field
// set is pinned by TestFleetSnapshotFieldSetIsExact.

type snapshotInterface struct {
	IfIndex     int    `json:"if_index"`
	IfName      string `json:"if_name"`
	AdminStatus string `json:"admin_status"`
	OperStatus  string `json:"oper_status"`
}

type snapshotDevice struct {
	IP          string              `json:"ip"`
	SysName     string              `json:"sys_name"`
	SysLocation string              `json:"sys_location"`
	DeviceType  string              `json:"device_type"`
	Resource    string              `json:"resource"` // resource directory name, as __meta_nl6_resource
	Interfaces  []snapshotInterface `json:"interfaces"`
}

type fleetSnapshot struct {
	TakenAt string           `json:"taken_at"` // RFC 3339, milliseconds, UTC
	Devices []snapshotDevice `json:"devices"`  // running devices, ascending IP
	Links   []LinkJSON       `json:"links"`    // Topology.ListLinks()
}

// fleetSnapshot returns the running devices in ascending numeric IP order,
// each with its interfaces in ascending if_index, and the topology links.
// A device without a state engine lists no interfaces. Stopped devices are
// left out.
func (sm *SimulatorManager) fleetSnapshot(now time.Time) fleetSnapshot {
	// Identity is copied under the read lock because DeleteDevice writes
	// running under it. The device pointer is kept for the interface reads
	// after the unlock: the resources and the metrics cycler are set once at
	// creation, and the interface state is atomic.
	type entry struct {
		dev  *DeviceSimulator
		info snapshotDevice
	}
	sm.mu.RLock()
	defaultRF := sm.defaultResourceKey
	if defaultRF == "" {
		defaultRF = defaultResourceFile
	}
	entries := make([]entry, 0, len(sm.devices))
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
		entries = append(entries, entry{dev: d, info: snapshotDevice{
			IP:          d.IP.String(),
			SysName:     name,
			SysLocation: loc,
			DeviceType:  getDeviceTypeFromResourceFile(rf),
			Resource:    resourceDirName(rf),
		}})
	}
	topo := sm.topology
	sm.mu.RUnlock()

	sort.Slice(entries, func(i, j int) bool {
		return bytes.Compare(net.ParseIP(entries[i].info.IP).To16(), net.ParseIP(entries[j].info.IP).To16()) < 0
	})
	devices := make([]snapshotDevice, 0, len(entries))
	for _, e := range entries {
		e.info.Interfaces = snapshotInterfaces(e.dev)
		devices = append(devices, e.info)
	}
	links := []LinkJSON{}
	if topo != nil {
		links = topo.ListLinks()
	}
	return fleetSnapshot{
		TakenAt: now.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
		Devices: devices,
		Links:   links,
	}
}

// snapshotInterfaces lists a device's interfaces by ascending if_index. The
// name comes from deviceIfNameFn, the source the trap and syslog exporters use.
func snapshotInterfaces(d *DeviceSimulator) []snapshotInterface {
	out := []snapshotInterface{}
	if d.metricsCycler == nil {
		return out
	}
	ic := d.metricsCycler.ifCounters.Load()
	if ic == nil || ic.State() == nil {
		return out
	}
	nameOf := deviceIfNameFn(d)
	for _, idx := range ic.SortedIfIndices() {
		snap := ic.State().Snapshot(idx)
		out = append(out, snapshotInterface{
			IfIndex:     idx,
			IfName:      nameOf(idx),
			AdminStatus: ifMIBStatusLabel(snap.Admin),
			OperStatus:  ifMIBStatusLabel(snap.Oper),
		})
	}
	return out
}

// fleetSnapshotHandler serves GET /api/v1/snapshot.
func fleetSnapshotHandler(w http.ResponseWriter, _ *http.Request) {
	if manager == nil {
		http.Error(w, "simulator not initialised", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(manager.fleetSnapshot(time.Now()))
}
