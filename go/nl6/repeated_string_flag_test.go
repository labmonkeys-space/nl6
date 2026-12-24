/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"flag"
	"slices"
	"testing"
)

func TestRepeatedStringFlagKeepsEveryEntry(t *testing.T) {
	fs := flag.NewFlagSet("nl6-test", flag.ContinueOnError)
	fs.SetOutput(&bytes.Buffer{})
	var idents repeatedStringFlag
	fs.Var(&idents, "netconf-tls-client-identity", "test")
	if err := fs.Parse([]string{
		"-netconf-tls-client-identity", "aa:bb=alice",
		"-netconf-tls-client-identity", "cc:dd=bob",
	}); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if want := []string{"aa:bb=alice", "cc:dd=bob"}; !slices.Equal(idents, want) {
		t.Fatalf("entries = %q, want %q", idents, want)
	}
	if got, want := fs.Lookup("netconf-tls-client-identity").Value.String(), "aa:bb=alice,cc:dd=bob"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

// The flag accepts any entry, as the flag.Func registration did; a malformed
// entry is still refused at startup by buildNetconfTLSIdentity, with the
// error text it always had.
func TestRepeatedStringFlagBadIdentityRejectedAsBefore(t *testing.T) {
	fs := flag.NewFlagSet("nl6-test", flag.ContinueOnError)
	fs.SetOutput(&bytes.Buffer{})
	var idents repeatedStringFlag
	fs.Var(&idents, "netconf-tls-client-identity", "test")
	if err := fs.Parse([]string{"-netconf-tls-client-identity", "bad"}); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	_, err := buildNetconfTLSIdentity(true, "", idents, "")
	if err == nil {
		t.Fatal("buildNetconfTLSIdentity accepted a malformed entry")
	}
	if got, want := err.Error(), `-netconf-tls-client-identity "bad": want fingerprint=username`; got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}
