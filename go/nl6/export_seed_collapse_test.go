/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"testing"
)

// cleanRESTSeed is the seed the create handler builds from a request that sets
// none of the seed's fields: the scenario parsers turn an omitted scenario
// into its clean value, and newSetAdmission turns an omitted write community
// and minimum into the zero policy.
func cleanRESTSeed(t *testing.T) ExportSeed {
	t.Helper()
	adm, err := newSetAdmission("", nil)
	if err != nil {
		t.Fatalf("newSetAdmission: %v", err)
	}
	return ExportSeed{
		IfErrorScenario: IfErrorClean,
		IfFlapScenario:  IfFlapClean,
		OpticalScenario: OpticalClean,
		SetAdmission:    adm,
	}
}

func TestCleanSeedCarriesNothing(t *testing.T) {
	seed := cleanRESTSeed(t)
	if !seed.carriesNothing() {
		t.Error("the seed of a request that sets none of its fields must collapse to nil")
	}
}

// A write-admission field sent alone used to be dropped with the seed: the
// write community, so every v1/v2c SET was discarded, and the v3 minimum, so a
// device asked to admit only authPriv writes admitted authNoPriv ones.
func TestSeedKeepsEveryWriteAdmissionField(t *testing.T) {
	rows := []struct {
		name           string
		writeCommunity string
		v3             *SNMPv3Config
	}{
		{"write_community", "writeme", nil},
		{"set_min_security_level priv", "", &SNMPv3Config{SetMinSecurityLevel: "priv"}},
		{"set_min_security_level none", "", &SNMPv3Config{SetMinSecurityLevel: "none"}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			adm, err := newSetAdmission(r.writeCommunity, r.v3)
			if err != nil {
				t.Fatalf("newSetAdmission: %v", err)
			}
			seed := cleanRESTSeed(t)
			seed.SetAdmission = adm
			if seed.carriesNothing() {
				t.Errorf("a request carrying only %s lost it with the seed", r.name)
			}
		})
	}
}

// Every field of ExportSeed keeps the seed when it differs from the clean
// request's value. The fields are enumerated by reflection, so a field added
// later is covered without editing this test.
func TestSeedKeepsEveryField(t *testing.T) {
	typ := reflect.TypeOf(ExportSeed{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		t.Run(f.Name, func(t *testing.T) {
			seed := cleanRESTSeed(t)
			setNonClean(t, reflect.ValueOf(&seed).Elem().Field(i), f.Name)
			if seed.carriesNothing() {
				t.Errorf("a request carrying only %s lost it with the seed", f.Name)
			}
		})
	}
}

// setNonClean gives v a value no clean request produces: a non-nil pointer, a
// string no scenario parser returns for an omitted field, a non-zero number,
// or, for a struct, the same for each of its fields.
func setNonClean(t *testing.T, v reflect.Value, name string) {
	t.Helper()
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
	case reflect.String:
		v.SetString("not-clean")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(v.Int() + 1)
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			setNonClean(t, v.Field(i), name+"."+v.Type().Field(i).Name)
		}
	default:
		t.Fatalf("%s has kind %s, which this test cannot set: extend setNonClean", name, v.Kind())
	}
}

// The handler must drop the seed through carriesNothing and nowhere else: a
// condition written out again in the handler is how fields were left out.
func TestCreateHandlerDropsTheSeedOnlyThroughCarriesNothing(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "web.go", nil, 0)
	if err != nil {
		t.Fatalf("parse web.go: %v", err)
	}
	var handler *ast.FuncDecl
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "createDevicesHandler" {
			handler = fn
		}
	}
	if handler == nil {
		t.Fatal("createDevicesHandler not found in web.go")
	}
	var drops, viaCarriesNothing int
	ast.Inspect(handler, func(n ast.Node) bool {
		ifs, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}
		for _, st := range ifs.Body.List {
			as, ok := st.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
				continue
			}
			lhs, ok1 := as.Lhs[0].(*ast.Ident)
			rhs, ok2 := as.Rhs[0].(*ast.Ident)
			if !ok1 || !ok2 || lhs.Name != "seed" || rhs.Name != "nil" {
				continue
			}
			drops++
			if call, ok := ifs.Cond.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "carriesNothing" {
					viaCarriesNothing++
				}
			}
		}
		return true
	})
	if drops != 1 || viaCarriesNothing != 1 {
		t.Errorf("createDevicesHandler sets seed = nil %d times, %d of them under seed.carriesNothing(); want exactly 1 and 1", drops, viaCarriesNothing)
	}
}
