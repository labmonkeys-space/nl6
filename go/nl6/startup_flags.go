/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"flag"
	"net/http"
)

// secretFlags names every flag whose value is a credential. They are never
// reported, set or not.
var secretFlags = map[string]bool{
	"profiling-pyroscope-basic-auth": true,
	"profiling-pyroscope-tenant":     true,
	"snmp-write-community":           true,
	"trap-community":                 true,
	"trap-snmpv3-password":           true,
	"trap-snmpv3-priv-password":      true,
	"trap-snmpv3-user":               true,
}

// reportedFlags names every flag the endpoint reports. A path to a key, a
// certificate or a CA file is reported; the file's content is not read.
var reportedFlags = map[string]bool{
	"auto-count":                   true,
	"auto-netmask":                 true,
	"auto-start-ip":                true,
	"datagram-mtu":                 true,
	"dns-debounce":                 true,
	"dns-domain":                   true,
	"dns-enable":                   true,
	"dns-listen":                   true,
	"dns-notify":                   true,
	"dns-reverse-zone":             true,
	"fidelity":                     true,
	"flow-active-timeout":          true,
	"flow-collector":               true,
	"flow-inactive-timeout":        true,
	"flow-nbar2":                   true,
	"flow-option-interface-table":  true,
	"flow-protocol":                true,
	"flow-source-per-device":       true,
	"flow-sub-agent-id":            true,
	"flow-template-interval":       true,
	"flow-tick-interval":           true,
	"flow-tick-sync":               true,
	"gnmi-catalog":                 true,
	"gnmi-dialout-collector":       true,
	"gnmi-dialout-encoding":        true,
	"gnmi-dialout-flavor":          true,
	"gnmi-dialout-interval":        true,
	"gnmi-dialout-mtls":            true,
	"gnmi-dialout-sub-mode":        true,
	"gnmi-dialout-tls":             true,
	"gnmi-dialout-tls-ca":          true,
	"gnmi-dialout-tls-insecure":    true,
	"gnmi-disable":                 true,
	"gnmi-mode":                    true,
	"gnmi-port":                    true,
	"gnmi-tls":                     true,
	"help":                         true,
	"if-error-scenario":            true,
	"if-failure-pct":               true,
	"if-flap-global-cap":           true,
	"if-flap-scenario":             true,
	"if-load-scenario":             true,
	"if-scenario":                  true,
	"nbar2-catalog":                true,
	"netconf-authorized-keys":      true,
	"netconf-callhome-client":      true,
	"netconf-callhome-device-id":   true,
	"netconf-enable":               true,
	"netconf-port":                 true,
	"netconf-tls-client-ca":        true,
	"netconf-tls-client-identity":  true,
	"netconf-tls-default-username": true,
	"netconf-tls-port":             true,
	"no-namespace":                 true,
	"optical-scenario":             true,
	"port":                         true,
	"profiling-force-gc":           true,
	"profiling-pyroscope":          true,
	"scenario-pen":                 true,
	"snmp-port":                    true,
	"snmp-set-min-security-level":  true,
	"snmpv3-auth":                  true,
	"snmpv3-engine-id":             true,
	"snmpv3-priv":                  true,
	"syslog-catalog":               true,
	"syslog-collector":             true,
	"syslog-format":                true,
	"syslog-framing":               true,
	"syslog-global-cap":            true,
	"syslog-interval":              true,
	"syslog-source-per-device":     true,
	"syslog-tls-ca":                true,
	"syslog-tls-insecure":          true,
	"syslog-transport":             true,
	"topology-config":              true,
	"topology-link-propagation":    true,
	"trap-catalog":                 true,
	"trap-collector":               true,
	"trap-global-cap":              true,
	"trap-inform-retries":          true,
	"trap-inform-timeout":          true,
	"trap-interval":                true,
	"trap-mode":                    true,
	"trap-snmp-version":            true,
	"trap-snmpv3-auth":             true,
	"trap-snmpv3-priv":             true,
	"trap-source-per-device":       true,
	"version":                      true,
	"yang-push-collector":          true,
}

// startupFlags returns the value each flag of fs in reportedFlags was
// started with, set or defaulted, keyed by name without the leading dash.
// A runtime switch such as POST /api/v1/fidelity does not change it. A flag
// in neither set is left out, like a secret one.
func startupFlags(fs *flag.FlagSet) map[string]string {
	flags := map[string]string{}
	fs.VisitAll(func(f *flag.Flag) {
		if reportedFlags[f.Name] {
			flags[f.Name] = f.Value.String()
		}
	})
	return flags
}

// startupFlagsHandler serves GET /api/v1/flags: {"flags": {"<name>": "<value>"}}
// in the data field of the API envelope, for the flags the simulator was
// started with.
func startupFlagsHandler(w http.ResponseWriter, _ *http.Request) {
	sendDataResponse(w, struct {
		Flags map[string]string `json:"flags"`
	}{startupFlags(flag.CommandLine)})
}
