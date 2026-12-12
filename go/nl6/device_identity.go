/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"errors"
	"fmt"
	"net"
	"unicode/utf8"
)

// maxDisplayStringOctets is the size bound of an RFC 2579 DisplayString, the
// syntax of sysName.0 and sysLocation.0 (RFC 3418). A caller-given sys_name or
// location is refused past it, and the syslog and trap load checks size the
// SysName template field at it, so no name the API accepts can overflow a
// catalog entry at fire time.
const maxDisplayStringOctets = 255

// validateCreateIdentity judges the identity fields of a create request:
// sys_name, location, latitude and longitude. They describe one device, so a
// batch of more than one is refused. It reads the request alone, so the
// handler runs it with the other field-shape checks, before the batch.
func validateCreateIdentity(req *CreateDevicesRequest) error {
	given := req.SysName != "" || req.Location != "" || req.Latitude != nil || req.Longitude != nil
	if !given {
		return nil
	}
	if req.DeviceCount != 1 {
		return fmt.Errorf("sys_name, location, latitude and longitude describe one device: device_count must be 1, got %d", req.DeviceCount)
	}
	if err := validateSysName(req.SysName); err != nil {
		return err
	}
	if err := validateLocation(req.Location); err != nil {
		return err
	}
	if (req.Latitude == nil) != (req.Longitude == nil) {
		return errors.New("latitude and longitude come as a pair")
	}
	if req.Latitude == nil {
		return nil
	}
	if req.Location == "" {
		return errors.New("latitude and longitude need a location")
	}
	// GET reports no coordinates for this string whatever the device holds
	// (ListDevices), so coordinates given with it would be stored and never
	// reported.
	if req.Location == unknownLocationName {
		return fmt.Errorf("location %q is how a device with no location reports, and it reports no coordinates: omit latitude and longitude", unknownLocationName)
	}
	if lat := *req.Latitude; lat < -90 || lat > 90 {
		return fmt.Errorf("latitude must be between -90 and 90, got %v", lat)
	}
	if lng := *req.Longitude; lng < -180 || lng > 180 {
		return fmt.Errorf("longitude must be between -180 and 180, got %v", lng)
	}
	return nil
}

// validateSysName refuses a name sysName.0 cannot carry. Printable ASCII
// only: DisplayString is NVT ASCII, every drawn name is ASCII, and the control
// characters NVT also admits would break the syslog HOSTNAME, a DNS label and
// the NETCONF and YANG-Push hostnames that carry the name. An empty value is
// the field's absence.
func validateSysName(v string) error {
	if err := validateIdentityString("sys_name", v); err != nil {
		return err
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x20 || c > 0x7e {
			return fmt.Errorf("sys_name must be printable ASCII (0x20 to 0x7E): byte 0x%02x at offset %d", c, i)
		}
	}
	return nil
}

// validateLocation refuses a location sysLocation.0 cannot carry. It admits
// UTF-8, unlike sys_name: the drawn locations are UTF-8 city names (37% of the
// shipped dataset is not ASCII, "São Paulo, Brazil" among the fallback
// cities), GET reports them, and a device read back must post again
// unchanged. Control characters are refused, as for sys_name.
func validateLocation(v string) error {
	if err := validateIdentityString("location", v); err != nil {
		return err
	}
	if !utf8.ValidString(v) {
		return errors.New("location must be valid UTF-8")
	}
	for i, r := range v {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			return fmt.Errorf("location must hold no control character: U+%04X at offset %d", r, i)
		}
	}
	return nil
}

// validateIdentityString holds the two rules sys_name and location share: the
// DisplayString size bound, and no value spelled like an SNMP exception, which
// the encoder would serve as that exception
// (context/snmp-resource-data-quality.md).
func validateIdentityString(field, v string) error {
	if len(v) > maxDisplayStringOctets {
		return fmt.Errorf("%s is %d octets, at most %d are allowed", field, len(v), maxDisplayStringOctets)
	}
	if isSNMPExceptionValue(v) {
		return fmt.Errorf("%s %q is the name of an SNMP exception and would be served as one", field, v)
	}
	return nil
}

// seedIdentity returns the name and location a device of this batch takes. A
// name of "" leaves the draw to reserveSysName; a missing location is drawn
// here, so the two creation paths draw it in one place.
//
// A caller-given name is reserved again here, at the device. The batch claimed
// it, but when the claim found the name held by the device already running at
// the address (a replay), a single DELETE, which does not take the create
// gate, can remove that device and release the name before the batch reaches
// the address. The batch then creates a new device there, and without this
// reservation it would serve a name no registry entry protects. Reserving a
// name the batch holds is a no-op, and the gate keeps every other creator from
// taking it in between. The batch's deferred releaseUnpublishedSysName drops
// it again if no device is published with it.
func (sm *SimulatorManager) seedIdentity(seed *ExportSeed) (string, WorldCity) {
	if seed == nil {
		return "", getRandomLocation()
	}
	if seed.SysName != "" {
		sm.mu.Lock()
		if sm.sysNamesInUse == nil {
			sm.sysNamesInUse = make(map[string]struct{})
		}
		sm.sysNamesInUse[seed.SysName] = struct{}{}
		sm.mu.Unlock()
	}
	if seed.Location != nil {
		return seed.SysName, *seed.Location
	}
	return seed.SysName, getRandomLocation()
}

// sysNameConflictError refuses a caller-given sys_name that conflicts with
// server state: a live device holds it, or a device already runs at the
// requested address under another name. createDevicesErrorResponse maps it to
// 409 without Retry-After, so a client tells it from the 409 of a batch in
// progress. It has no PublicMessage, which would make it a 400: its message
// names only what the caller sent and the fleet's own addresses and names.
type sysNameConflictError struct{ msg string }

func (e *sysNameConflictError) Error() string { return e.msg }

// claimSysName reserves a caller-given sysName for the device the batch
// creates at ip. It checks and reserves under one hold of sm.mu, and the batch
// calls it under createBatchGate before any resource is committed.
//
// A device already running at ip is the replay of a manifest: the batch counts
// it as created and leaves it as it is. Under the same name that is the
// request it already satisfies, so it is accepted and the name stays with that
// device. Under another name the request would be accepted and ignored, so it
// is refused.
//
// The batch drops a claim it does not publish with releaseUnpublishedSysName,
// which keeps a name the device at ip holds.
func (sm *SimulatorManager) claimSysName(name string, ip net.IP) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if d := sm.devicesByIP[ip.String()]; d != nil {
		if d.sysName == name {
			return nil
		}
		return &sysNameConflictError{msg: fmt.Sprintf("a device already runs at %s with sys_name %q, not %q", ip, d.sysName, name)}
	}
	if _, held := sm.sysNamesInUse[name]; held {
		for addr, d := range sm.devicesByIP {
			if d.sysName == name {
				return &sysNameConflictError{msg: fmt.Sprintf("sys_name %q is held by the device at %s", name, addr)}
			}
		}
		return &sysNameConflictError{msg: fmt.Sprintf("sys_name %q is held by another device", name)}
	}
	if sm.sysNamesInUse == nil {
		sm.sysNamesInUse = make(map[string]struct{})
	}
	sm.sysNamesInUse[name] = struct{}{}
	return nil
}

// releaseUnpublishedSysName drops a claim the batch did not turn into a
// published device: a failed TUN creation or Start, or a refusal after the
// claim. A name the device at ip holds is kept, whether the batch published it
// or it was already running there (a replay). A second release of a name the
// Start failure branch already released is harmless, and the batch gate keeps
// any other batch from reserving the name in between.
func (sm *SimulatorManager) releaseUnpublishedSysName(name string, ip net.IP) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if d := sm.devicesByIP[ip.String()]; d != nil && d.sysName == name {
		return
	}
	sm.releaseSysNameLocked(name)
}

// seedCarriesNothing reports whether the create handler may drop a REST
// batch's seed, which it does so CreateDevices receives the exact "no export"
// signal. A request whose only non-default field is one this does not check
// loses that field with the seed.
func seedCarriesNothing(seed *ExportSeed) bool {
	return seed.Flow == nil && seed.Traps == nil && seed.Syslog == nil && seed.GnmiDialout == nil && seed.NetconfCallHome == nil && seed.YangPush == nil &&
		seed.IfErrorScenario == IfErrorClean && seed.IfFlapScenario == IfFlapClean &&
		seed.OpticalScenario == OpticalClean && seed.SysName == "" && seed.Location == nil
}
