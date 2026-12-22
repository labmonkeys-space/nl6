/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"unicode/utf8"
)

// maxDisplayStringOctets is the size bound of an RFC 2579 DisplayString, the
// syntax of sysName.0 and sysLocation.0 (RFC 3418). A caller-given sys_name or
// location is refused past it. Every shipped syslog and trap catalog entry fits
// a name this long; the load checks size a shorter one, so a custom entry can
// overflow at fire time (syslogWorstCaseCtx, trapWorstCaseCtx).
const maxDisplayStringOctets = 255

// requestIdentity returns the name and the location a create request gives,
// for its seed. A location without coordinates is marked NoCoordinates, so the
// device reports none rather than 0,0. It runs after validateCreateIdentity,
// which requires both coordinates or neither, and a location with them.
func requestIdentity(req *CreateDevicesRequest) (string, *WorldCity) {
	if req.Location == "" {
		return req.SysName, nil
	}
	loc := WorldCity{Name: req.Location, NoCoordinates: req.Latitude == nil}
	if req.Latitude != nil {
		loc.Latitude, loc.Longitude = *req.Latitude, *req.Longitude
	}
	return req.SysName, &loc
}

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

// reserveDeviceIdentity returns the name and the location of the device the
// batch creates at ip, and reserves the name. What the seed does not carry is
// drawn: the location here, the name by reserveSysName, which reserves it. Both
// creation paths take their identity here, so they draw it in one place.
//
// Both draws are seeded from ip. A drawn location is a function of ip alone. A
// drawn name also depends on the names held at the call, which is why only
// reserveBatchIdentities calls this, in ascending IP order.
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
func (sm *SimulatorManager) reserveDeviceIdentity(seed *ExportSeed, typeSlug string, ip net.IP) (string, WorldCity) {
	var loc WorldCity
	if seed != nil && seed.Location != nil {
		loc = *seed.Location
	} else {
		loc = getRandomLocation(newSeededRand(deviceSeed(ip) ^ sysLocationSeedSalt))
	}
	if seed == nil || seed.SysName == "" {
		return sm.reserveSysName(typeSlug, ip), loc
	}
	sm.mu.Lock()
	sm.sysNamesLocked()[seed.SysName] = struct{}{}
	sm.mu.Unlock()
	return seed.SysName, loc
}

// batchIdentity is the address of one device of a batch and the identity
// reserved for it. running marks an address where a device already runs: the
// batch leaves that device as it is, so nothing is reserved for it and sysName
// and location are empty.
type batchIdentity struct {
	ip       net.IP
	running  bool
	sysName  string
	location WorldCity
}

// reserveBatchIdentities reserves the identity of every device a batch of
// count devices will create, before the batch creates any. The addresses
// start at sm.currentIP and ascend through the hosts of the /prefix network;
// device i is of the type resourceFiles[i%len(resourceFiles)]. The caller
// holds createBatchGate and releases the name of every device it then fails
// to create.
//
// Both creation paths take their identities here, because a drawn name depends
// on the names already held. Reserving the whole batch in ascending order
// makes each name depend only on the lower addresses of the batch and on the
// fleet before it, so the same batch reproduces its names at every start and
// a larger one keeps them. Reserving per device let a failed device, and in
// the parallel path goroutine timing, decide which of two colliding devices
// kept the plain name.
func (sm *SimulatorManager) reserveBatchIdentities(seed *ExportSeed, count, prefix int, resourceFiles []string) []batchIdentity {
	sm.mu.RLock()
	ip := sm.currentIP
	sm.mu.RUnlock()

	identities := make([]batchIdentity, count)
	for i := range identities {
		id := &identities[i]
		id.ip = slices.Clone(ip)
		ip = nextHost(ip, prefix)

		sm.mu.RLock()
		_, id.running = sm.deviceIPs[id.ip.String()]
		sm.mu.RUnlock()
		if id.running {
			continue
		}
		typeSlug := slugifyDeviceType(resourceFiles[i%len(resourceFiles)])
		id.sysName, id.location = sm.reserveDeviceIdentity(seed, typeSlug, id.ip)
	}
	return identities
}

// identityCountError refuses a seed that gives one name or one location to a
// batch of several devices. The handler refuses device_count other than 1
// first, so only another caller reaches it. It is caller data, so
// createDevicesErrorResponse answers 400 through PublicMessage.
type identityCountError struct{ count int }

func (e *identityCountError) Error() string {
	return fmt.Sprintf("sys_name and location describe one device, but the batch creates %d", e.count)
}

// PublicMessage holds the count and constant text only.
func (e *identityCountError) PublicMessage() string { return e.Error() }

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
	sm.sysNamesLocked()[name] = struct{}{}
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
