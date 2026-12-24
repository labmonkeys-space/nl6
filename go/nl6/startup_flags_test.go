/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// registeredFlagSet is registeredFlags (docs_catalog_drift_test.go), the
// source scan of every flag the simulator registers, as a set. The flags are
// registered inside main, so they are absent from flag.CommandLine under go
// test. The checks stop a scan that silently matched nothing from passing.
func registeredFlagSet(t *testing.T) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, n := range registeredFlags(t) {
		names[n] = true
	}
	if len(names) < 90 {
		t.Fatalf("source scan found %d flag names, want at least 90: the scan no longer matches how flags are registered", len(names))
	}
	for _, want := range []string{"port", "netconf-enable"} {
		if !names[want] {
			t.Fatalf("source scan did not find flag %q: the scan no longer matches how flags are registered", want)
		}
	}
	return names
}

func TestStartupFlagsEveryFlagClassified(t *testing.T) {
	for name := range registeredFlagSet(t) {
		if reportedFlags[name] == secretFlags[name] {
			t.Errorf("flag %q must be in exactly one of the two sets: add it to reportedFlags or secretFlags in startup_flags.go", name)
		}
	}
}

func TestStartupFlagsNoStaleNames(t *testing.T) {
	registered := registeredFlagSet(t)
	for _, set := range []map[string]bool{reportedFlags, secretFlags} {
		for name := range set {
			if !registered[name] {
				t.Errorf("flag %q is classified in startup_flags.go but no longer registered; remove it", name)
			}
		}
	}
}

// serveStartupFlags answers GET /api/v1/flags from the real handler with fs
// standing in for flag.CommandLine.
func serveStartupFlags(t *testing.T, fs *flag.FlagSet) string {
	t.Helper()
	orig := flag.CommandLine
	flag.CommandLine = fs
	t.Cleanup(func() { flag.CommandLine = orig })
	rec := httptest.NewRecorder()
	startupFlagsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/flags", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	return rec.Body.String()
}

func newTestFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("nl6-test", flag.ContinueOnError)
	fs.SetOutput(&bytes.Buffer{})
	return fs
}

func TestStartupFlagsOmitsSecrets(t *testing.T) {
	// The credentials the endpoint must never carry. Moving one of these to
	// reportedFlags fails here.
	credentials := []string{
		"profiling-pyroscope-basic-auth",
		"profiling-pyroscope-tenant",
		"snmp-write-community",
		"trap-community",
		"trap-snmpv3-password",
		"trap-snmpv3-user",
		"trap-snmpv3-priv-password",
	}
	fs := newTestFlagSet()
	var args []string
	for _, name := range credentials {
		if !secretFlags[name] || reportedFlags[name] {
			t.Errorf("flag %q carries a credential and must be in secretFlags only", name)
		}
		fs.String(name, "", "")
		args = append(args, "-"+name, "hunter2")
	}
	// A flag in neither set is not reported either.
	fs.String("unclassified-flag", "", "")
	args = append(args, "-unclassified-flag", "hunter2")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	body := serveStartupFlags(t, fs)
	if strings.Contains(body, "hunter2") {
		t.Errorf("body carries a secret value: %s", body)
	}
	for _, name := range append(credentials, "unclassified-flag") {
		if strings.Contains(body, name) {
			t.Errorf("body names flag %q: %s", name, body)
		}
	}
}

func TestStartupFlagsReportsValueInForce(t *testing.T) {
	fs := newTestFlagSet()
	fs.Bool("netconf-enable", false, "")
	fs.Int("netconf-port", netconfDefaultPort, "")
	if err := fs.Parse([]string{"-netconf-enable"}); err != nil {
		t.Fatal(err)
	}
	body := serveStartupFlags(t, fs)
	var resp struct {
		Success bool `json:"success"`
		Data    struct {
			Flags map[string]string `json:"flags"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success || !strings.HasPrefix(body, `{"success":true,"message":"Success","data":{"flags":`) {
		t.Fatalf("body %s is not the success envelope", body)
	}
	want := map[string]string{"netconf-enable": "true", "netconf-port": "830"}
	if !maps.Equal(resp.Data.Flags, want) {
		t.Fatalf("flags = %v, want %v", resp.Data.Flags, want)
	}
}

func TestStartupFlagsReportsRepeatedFlag(t *testing.T) {
	fs := newTestFlagSet()
	var idents repeatedStringFlag
	fs.Var(&idents, "netconf-tls-client-identity", "")
	if err := fs.Parse([]string{
		"-netconf-tls-client-identity", "aa:bb=alice",
		"-netconf-tls-client-identity", "cc:dd=bob",
	}); err != nil {
		t.Fatal(err)
	}
	got := startupFlags(fs)["netconf-tls-client-identity"]
	if want := "aa:bb=alice,cc:dd=bob"; got != want {
		t.Fatalf("reported %q, want %q", got, want)
	}
	// The check above holds only for a flag.Value whose String() reports the
	// entries; a flag.Func registration in main would report "".
	if fn := flagRegistrationFunc(t, "simulator.go", "netconf-tls-client-identity"); fn != "Var" {
		t.Fatalf("simulator.go registers netconf-tls-client-identity with flag.%s, want flag.Var on a repeatedStringFlag, so the report holds its entries", fn)
	}
}

// flagRegistrationFunc returns the name of the flag function that registers
// the flag name in the Go source file path, for example "Var" or "Func".
// It fails the test unless exactly one call registers it.
func flagRegistrationFunc(t *testing.T, path, name string) string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !flagReceiver(sel.X) {
			return true
		}
		idx, ok := flagNameArg[sel.Sel.Name]
		if !ok || idx >= len(call.Args) {
			return true
		}
		if lit, ok := call.Args[idx].(*ast.BasicLit); ok && lit.Value == strconv.Quote(name) {
			found = append(found, sel.Sel.Name)
		}
		return true
	})
	if len(found) != 1 {
		t.Fatalf("%s registers flag %q %d times, want once", path, name, len(found))
	}
	return found[0]
}
