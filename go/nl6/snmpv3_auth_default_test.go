/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import "testing"

// An operator who enables SNMPv3 without choosing an authentication protocol
// must not end up on MD5. MD5 is broken, so it has to be an explicit choice.
func TestSNMPv3AuthDefaultsToSHA1(t *testing.T) {
	if got := parseAuthProtocol(defaultSNMPv3Auth); got != SNMPV3_AUTH_SHA1 {
		t.Errorf("-snmpv3-auth defaults to %q, which resolves to %d, want SHA-1 (%d)",
			defaultSNMPv3Auth, got, SNMPV3_AUTH_SHA1)
	}
}
