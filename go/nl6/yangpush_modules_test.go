/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"regexp"
	"slices"
	"testing"
)

var (
	yangTestStringRe  = regexp.MustCompile(`(?s)"(?:[^"\\]|\\.)*"`)
	yangTestCommentRe = regexp.MustCompile(`(?s)/\*.*?\*/`)
	yangTestImportRe  = regexp.MustCompile(`(?m)^\s*import\s+(\S+)`)
)

// vrpNoSource lists, with the revision the library names, every module an
// embedded module imports that nl6 holds no source for. get-schema answers
// invalid-value for these. The closure is complete today, so it is empty.
var vrpNoSource = map[string]string{}

func TestVrpYangModuleClosure(t *testing.T) {
	served := map[string]bool{}
	for _, m := range vrpYangModules() {
		served[m.Name] = true
	}
	if len(served) == 0 {
		t.Fatal("no modules served")
	}
	for _, m := range vrpYangModules() {
		src := yangTestCommentRe.ReplaceAllString(string(m.Source), "")
		src = yangTestStringRe.ReplaceAllString(src, `""`)
		for _, im := range yangTestImportRe.FindAllStringSubmatch(src, -1) {
			if served[im[1]] {
				continue
			}
			rev, ok := vrpNoSource[im[1]]
			if !ok {
				t.Errorf("%s imports %s, which is neither embedded nor in vrpNoSource", m.Name, im[1])
				continue
			}
			if !vrpLibraryLists(im[1], rev) {
				t.Errorf("vrpNoSource %s@%s is not in the library", im[1], rev)
			}
		}
	}
}

// vrpLibraryLists reports whether the served library names module at
// revision, in yang-library or modules-state.
func vrpLibraryLists(module, revision string) bool {
	re := regexp.MustCompile(`<name>` + regexp.QuoteMeta(module) + `</name>\s*<revision>` + regexp.QuoteMeta(revision) + `</revision>`)
	return re.Match(vrpYangLibrary)
}

func TestVrpContentIDFromLibrary(t *testing.T) {
	if got := vrpContentID(); got != "2338653103" {
		t.Fatalf("vrpContentID() = %q, want 2338653103", got)
	}
}

func TestVrpEmbeddedModulesAreListed(t *testing.T) {
	for _, m := range vrpYangModules() {
		if !vrpLibraryLists(m.Name, m.Revision) {
			t.Errorf("embedded %s@%s is not in the library", m.Name, m.Revision)
		}
	}
}

// Every Huawei deviation of an embedded module with a source at the listed
// revision is embedded.
func TestVrpDeviationsEmbedded(t *testing.T) {
	for name, rev := range map[string]string{
		"huawei-ietf-interfaces-deviations-NE8000-F1A":         "2026-02-24",
		"huawei-ietf-ip-deviations-NE8000-F1A":                 "2026-02-24",
		"huawei-ietf-yang-push-deviations-NE8000-F1A":          "2025-02-24",
		"huawei-ietf-yang-push-revision-deviations-NE8000-F1A": "2025-02-24",
	} {
		if _, ok := vrpYangModule(name, rev); !ok {
			t.Errorf("%s@%s is not embedded", name, rev)
		}
	}
	if n := len(vrpYangModules()); n != 38 {
		t.Errorf("%d modules embedded, want 38", n)
	}
}

func TestVrpYangModuleRevisions(t *testing.T) {
	want := map[string]string{
		"ietf-interfaces":               "2018-02-20",
		"ietf-yang-push":                "2019-09-09",
		"ietf-subscribed-notifications": "2019-09-09",
		"ietf-udp-notif-transport":      "2025-06-04",
		"ietf-yp-notification":          "2025-06-04",
		"ietf-yp-observation":           "2025-06-04",
		"ietf-yang-library-augmentedby": "2025-05-28",
		"ietf-distributed-notif":        "2025-04-12",
		"ietf-yang-patch":               "2017-02-22",
		"ietf-yang-push-revision":       "2025-08-29",
		"ietf-netconf-monitoring":       "2010-10-04",
		"ietf-udp-client":               "2025-06-10",
	}
	for name, rev := range want {
		m, ok := vrpYangModule(name, "")
		if !ok {
			t.Errorf("%s not served", name)
			continue
		}
		if m.Revision != rev {
			t.Errorf("%s revision = %s, want %s", name, m.Revision, rev)
		}
		if m.Namespace == "" || len(m.Source) == 0 {
			t.Errorf("%s has empty namespace or source", name)
		}
		if _, ok := vrpYangModule(name, rev); !ok {
			t.Errorf("%s@%s not found by explicit revision", name, rev)
		}
		if _, ok := vrpYangModule(name, "1999-01-01"); ok {
			t.Errorf("%s found at bogus revision", name)
		}
	}
	mods := vrpYangModules()
	if !slices.IsSortedFunc(mods, func(a, b yangModule) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	}) {
		t.Error("modules not sorted by name")
	}
}
