/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"embed"
	"fmt"
	"hash/fnv"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"sync"
)

// The YANG library and module sources of simulated huawei_ne8000 devices.
// The library is the <data> content of the IETF 127 router's get reply, kept
// byte for byte; vrpServedLibrary derives what is served from it. A module
// source is embedded only at the revision the library lists; every other
// listed module answers get-schema with invalid-value. Files are named
// <name>@<revision>.yang.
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

// vrpServedLibrary returns the library huawei_ne8000 serves and its
// content-id, derived from the captured library at first use.
var vrpServedLibrary = sync.OnceValues(func() ([]byte, string) {
	return servedYangLibrary(vrpYangLibrary, vrpYangList())
})

// vrpContentID returns the decimal content-id of the served library, as the
// hello and subscription-started carry it.
func vrpContentID() string {
	_, id := vrpServedLibrary()
	return id
}

var (
	// yangLibRefLineRe matches a whole line of a yang library that holds one
	// reference: a deviation leaf or an augmented-by entry naming a module
	// (group 1 or 2), or a modules-state deviation naming a module (group 3)
	// at a revision (group 4).
	yangLibRefLineRe = regexp.MustCompile(`(?m)^[ \t]*(?:<deviation>([\w.-]+)</deviation>|<augmented-by[^>]*>([\w.-]+)</augmented-by>|<deviation>\s*<name>([\w.-]+)</name>\s*<revision>([^<]+)</revision>\s*</deviation>)\n`)
	// yangLibModuleRe matches the name and revision of a module entry, never
	// of a submodule or an import-only module.
	yangLibModuleRe = regexp.MustCompile(`<module>\s*<name>([^<]+)</name>\s*<revision>([^<]+)</revision>`)
	// yangLibIDRe matches the content-id and module-set-id elements with
	// their value in between.
	yangLibIDRe = regexp.MustCompile(`(<content-id>|<module-set-id>)[^<]*(</)`)
)

// servedYangLibrary derives the library nl6 serves from captured, a get
// reply holding <yang-library> followed by <modules-state>, and the modules
// it holds a source for. Every module entry stays as captured. A deviation
// or augmented-by reference stays only when sources hold the module it names
// at the revision the library lists for it; otherwise its line is cut. A
// collector that walks these references fetches each module through
// get-schema and aborts on the first one it cannot fetch, so a library that
// names a module without a source cannot be loaded at all.
//
// contentID is a decimal uint32, as the router writes its own, and fills
// both <content-id> and <module-set-id>. It is the FNV-32a hash of the
// served library with those two values empty. It cannot be the router's:
// collectors cache a library by content-id, and the served library is not
// the router's.
func servedYangLibrary(captured []byte, sources []yangModule) (lib []byte, contentID string) {
	yangLibrary, modulesState := ypSplitLibrary(captured)
	for _, part := range [][]byte{yangLibrary, modulesState} {
		// A reference in the yang-library form names no revision; it means
		// the revision the part lists for the module. Each part lists a
		// module at one revision.
		listed := map[string]string{}
		for _, m := range yangLibModuleRe.FindAllSubmatch(part, -1) {
			listed[string(m[1])] = string(m[2])
		}
		lib = append(lib, yangLibRefLineRe.ReplaceAllFunc(part, func(line []byte) []byte {
			g := yangLibRefLineRe.FindSubmatch(line)
			// The three alternatives of the regexp are exclusive, so exactly
			// one of the name groups is non-empty.
			name := string(g[1]) + string(g[2]) + string(g[3])
			rev, ok := listed[name]
			if g[4] != nil {
				rev, ok = string(g[4]), true
			}
			if _, has := findYangModule(sources, name, rev); ok && has {
				return line
			}
			return nil
		})...)
	}
	lib = yangLibIDRe.ReplaceAll(lib, []byte("$1$2"))
	h := fnv.New32a()
	h.Write(lib)
	contentID = strconv.FormatUint(uint64(h.Sum32()), 10)
	return yangLibIDRe.ReplaceAll(lib, []byte("${1}"+contentID+"${2}")), contentID
}

const yangLibNS = "urn:ietf:params:xml:ns:yang:ietf-yang-library"
