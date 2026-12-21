/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import "testing"

// The id of a subscriptions filter selects one subscription, every
// subscription when it is absent or empty, and nothing when it is not a
// positive 32-bit number.
func TestNetconfSubscriptionIDFilter(t *testing.T) {
	const open = `<subscriptions xmlns="urn:ietf:params:xml:ns:yang:ietf-subscribed-notifications">`
	for _, c := range []struct {
		name, node string
		id         uint32
		ok         bool
	}{
		{"no subscription", open + `</subscriptions>`, 0, true},
		{"empty id", open + `<subscription><id/></subscription></subscriptions>`, 0, true},
		{"one id", open + `<subscription><id> 104 </id></subscription></subscriptions>`, 104, true},
		{"zero", open + `<subscription><id>0</id></subscription></subscriptions>`, 0, false},
		{"not a number", open + `<subscription><id>abc</id></subscription></subscriptions>`, 0, false},
		{"negative", open + `<subscription><id>-1</id></subscription></subscriptions>`, 0, false},
		{"past 32 bits", open + `<subscription><id>4294967296</id></subscription></subscriptions>`, 0, false},
	} {
		if id, ok := netconfSubscriptionIDFilter([]byte(c.node)); id != c.id || ok != c.ok {
			t.Errorf("%s: got (%d, %v), want (%d, %v)", c.name, id, ok, c.id, c.ok)
		}
	}
}
