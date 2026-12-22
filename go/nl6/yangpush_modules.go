/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"embed"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"sync"
)

// The YANG library and module sources of simulated huawei_ne8000 devices.
// The library is the <data> content of the IETF 127 router's get reply,
// served unchanged. A module source is embedded only at the revision the
// library lists; every other listed module answers get-schema with
// invalid-value. Files are named <name>@<revision>.yang.
// resources/huawei_ne8000/README.md records where each file comes from.
var (
	//go:embed resources/huawei_ne8000/netconf/get-yang-library.xml
	vrpYangLibrary []byte

	//go:embed resources/huawei_ne8000/yang/*.yang
	vrpYangFS embed.FS
)

type yangModule struct {
	Name, Revision, Namespace string
	// Prefix is the module's own prefix statement.
	Prefix string
	Source []byte
}

var (
	yangModuleRe    = regexp.MustCompile(`(?m)^\s*module\s+([\w.-]+)\s*\{`)
	yangRevisionRe  = regexp.MustCompile(`(?m)^\s*revision\s+"?(\d{4}-\d{2}-\d{2})"?`)
	yangNamespaceRe = regexp.MustCompile(`(?m)^\s*namespace\s+"?([^";\s]+)"?\s*;`)
	// The module's own prefix precedes every import, so the first prefix
	// statement is the module's.
	yangPrefixRe = regexp.MustCompile(`(?m)^\s*prefix\s+"?([\w.-]+)"?\s*;`)
)

// vrpYangList is the served set, parsed once.
var vrpYangList = sync.OnceValue(func() []yangModule {
	return loadYangModules(vrpYangFS, "resources/huawei_ne8000/yang")
})

func vrpYangModules() []yangModule { return slices.Clone(vrpYangList()) }

// vrpYangModule returns the served module. An empty revision matches the
// served revision.
func vrpYangModule(name, revision string) (yangModule, bool) {
	return findYangModule(vrpYangList(), name, revision)
}

// loadYangModules parses every file in dir of fsys, sorted by module name.
// Each file must be named <name>@<revision>.yang after the module it holds.
// Embedded files are fixed at build time, so one that breaks the rule panics.
func loadYangModules(fsys embed.FS, dir string) []yangModule {
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		panic(err)
	}
	var mods []yangModule
	for _, e := range entries {
		src, err := fsys.ReadFile(path.Join(dir, e.Name()))
		if err != nil {
			panic(err)
		}
		m := yangModule{Source: src}
		if g := yangModuleRe.FindSubmatch(src); g != nil {
			m.Name = string(g[1])
		}
		if g := yangRevisionRe.FindSubmatch(src); g != nil {
			m.Revision = string(g[1])
		}
		if g := yangNamespaceRe.FindSubmatch(src); g != nil {
			m.Namespace = string(g[1])
		}
		if g := yangPrefixRe.FindSubmatch(src); g != nil {
			m.Prefix = string(g[1])
		}
		if m.Name == "" || m.Revision == "" || m.Namespace == "" || m.Prefix == "" {
			panic(fmt.Sprintf("yang file %s: cannot parse name, revision, namespace and prefix", e.Name()))
		}
		if want := m.Name + "@" + m.Revision + ".yang"; want != e.Name() {
			panic(fmt.Sprintf("yang file %s should be named %s", e.Name(), want))
		}
		mods = append(mods, m)
	}
	sort.Slice(mods, func(i, j int) bool { return mods[i].Name < mods[j].Name })
	return mods
}

// findYangModule returns the module of mods called name. An empty revision
// matches any revision.
func findYangModule(mods []yangModule, name, revision string) (yangModule, bool) {
	for _, m := range mods {
		if m.Name == name && (revision == "" || revision == m.Revision) {
			return m, true
		}
	}
	return yangModule{}, false
}

// vrpContentID returns the decimal content-id of the served library, as the
// hello and subscription-started carry it. The library is embedded, so one
// without a decimal content-id is a build defect and panics at first use.
var vrpContentID = sync.OnceValue(func() string {
	m := regexp.MustCompile(`<content-id>(\d+)</content-id>`).FindSubmatch(vrpYangLibrary)
	if m == nil {
		panic("huawei_ne8000 yang library: no decimal content-id")
	}
	return string(m[1])
})

const yangLibNS = "urn:ietf:params:xml:ns:yang:ietf-yang-library"

// vrpYangLibraryXML returns the <yang-library> (RFC 8525) and <modules-state>
// (RFC 7895) data for a <get> reply.
func vrpYangLibraryXML() []byte { return vrpYangLibrary }
