/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"encoding/hex"
	"unicode/utf8"
)

// octetsToResponse turns the hex of an OCTET STRING into the text nl6 serves
// it from. A resource value is a JSON string, which carries any valid UTF-8
// unchanged and no other byte, so other octets are not ok.
func octetsToResponse(hexValue string) (string, bool) {
	b, err := hex.DecodeString(hexValue)
	if err != nil || !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}
