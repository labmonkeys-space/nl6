/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeNL6 serves the endpoints the runner calls from an in-memory fleet. The
// journal endpoint is the fakeJournal of wait_test.go. Every request is
// recorded in arrival order so a test can assert the order.
type fakeNL6 struct {
	journal *fakeJournal

	mu       sync.Mutex
	flags    map[string]string
	silent   bool
	devices  map[string]map[string]any // by IP, each as GET /api/v1/devices lists it
	requests []fakeRequest
	// onPost holds the rows the journal gets when a POST to the path arrives,
	// appended before the answer, as nl6 records a send before it replies.
	onPost map[string][]Row
	// onCreate, when set, runs as a device POST arrives.
	onCreate func()
	// busyCreates is how many device POSTs answer 409 with Retry-After: 1.
	busyCreates int
	// conflict, when set, makes every device POST answer 409 without
	// Retry-After and with this message.
	conflict string
	// shortBatch is how many devices of each batch fail to start: the answer
	// reports fewer created than requested, as nl6 does under pressure.
	shortBatch int
	// failDeletes makes every device DELETE answer 500.
	failDeletes bool
	// deleteDelay is how long a device DELETE takes.
	deleteDelay time.Duration
	// createDelay is how long a device POST takes. Like nl6, the fake answers
	// when the batch is done and finishes it even when the client has gone,
	// and GET /api/v1/status reports the batch while it runs.
	createDelay     time.Duration
	batchInProgress bool
	// creates counts the device POSTs still running, so a test can wait for
	// an abandoned batch to finish.
	creates sync.WaitGroup

	// scenario is the one load-test scenario the fake holds, nil before a
	// submit. A running scenario refuses device deletes, as nl6 does.
	scenario *fakeScenario
	// statusScript lists the phases the next status reads answer, one per
	// read; once it is spent the scenario's own phase answers.
	statusScript []string
	// statusFails makes every scenario status read answer 500.
	statusFails bool
	// armConflict, when set, makes arm answer 409 with this message.
	armConflict string
	// startConflict, when set, makes start answer 409 with this message.
	startConflict string
	// report is the exact body the report and stop endpoints answer.
	report string
}

type fakeScenario struct {
	id, phase string
}

const fakeScenarioID = "s-000001"

type fakeRequest struct {
	Method, Path, Body string
}

func (r fakeRequest) String() string { return r.Method + " " + r.Path }

func newFakeNL6(t *testing.T) (*fakeNL6, *Client) {
	t.Helper()
	f := &fakeNL6{
		journal: &fakeJournal{startSeq: 1},
		flags:   map[string]string{"netconf-enable": "true", "fidelity": "false"},
		devices: map[string]map[string]any{},
		onPost:  map[string][]Row{},
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, NewClient(srv.URL)
}

// addDevice puts a device in the fleet without a request, as one created
// before the run.
func (f *fakeNL6) addDevice(ip string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devices[ip] = map[string]any{"id": "dev-" + ip, "ip": ip}
}

func (f *fakeNL6) deviceIPs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.devices))
}

// log returns the requests as "METHOD path", the journal switch written as
// "journal start" or "journal stop", and journal reads left out.
func (f *fakeNL6) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		switch {
		case r.Path == "/api/v1/journal" && r.Method == http.MethodGet:
		case r.Path == "/api/v1/journal" && strings.Contains(r.Body, "true"):
			out = append(out, "journal start")
		case r.Path == "/api/v1/journal":
			out = append(out, "journal stop")
		default:
			out = append(out, r.String())
		}
	}
	return out
}

// body returns the body of the first request to path.
func (f *fakeNL6) body(t *testing.T, path string) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.requests {
		if r.Path == path {
			return r.Body
		}
	}
	t.Fatalf("no request to %s", path)
	return ""
}

func (f *fakeNL6) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, fakeRequest{r.Method, r.URL.Path, string(body)})
	f.mu.Unlock()

	if r.URL.Path == "/api/v1/journal" {
		r.Body = io.NopCloser(bytes.NewReader(body))
		f.journal.ServeHTTP(w, r)
		return
	}
	route := r.Method + " " + r.URL.Path
	if route == "POST /api/v1/devices" {
		f.create(w, body) // takes f.mu itself, and not for the whole batch
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case route == "GET /api/v1/version":
		_, _ = fmt.Fprint(w, `{"version":"v9.9.9"}`)
	case route == "GET /api/v1/flags":
		envelope(w, map[string]any{"flags": f.flags})
	case route == "GET /api/v1/fidelity":
		envelope(w, map[string]any{"silent": f.silent, "startup_flag": false})
	case route == "GET /api/v1/status":
		envelope(w, map[string]any{
			"create_batch_in_progress": f.batchInProgress, "create_batch_requested": 0,
			"resource_reload_in_progress": false, "delete_all_in_progress": false,
			"total_devices": len(f.devices), "running_devices": len(f.devices),
		})
	case route == "GET /api/v1/snapshot":
		envelope(w, map[string]any{"devices": len(f.devices)})
	case route == "GET /api/v1/devices":
		list := []map[string]any{}
		for _, ip := range slices.Sorted(maps.Keys(f.devices)) {
			list = append(list, f.devices[ip])
		}
		envelope(w, list)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/devices/"):
		if f.failDeletes {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, `{"success":false,"message":"boom"}`)
			return
		}
		if f.scenario != nil && f.scenario.phase == "running" {
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprint(w, `{"success":false,"message":"fleet membership is frozen"}`)
			return
		}
		time.Sleep(f.deleteDelay)
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/devices/")
		for ip, d := range f.devices {
			if d["id"] == id {
				delete(f.devices, ip)
				_, _ = fmt.Fprint(w, `{"success":true,"message":"Device deleted"}`)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"success":false,"message":"device not found"}`)
	case strings.HasPrefix(r.URL.Path, "/api/v1/scenarios"):
		f.serveScenario(w, r, body)
	case route == "POST /api/v1/yangpush/reset":
		f.reset(w, body)
	case route == "POST /api/v1/topology":
		w.WriteHeader(http.StatusCreated)
		w.Write(body)
	case r.Method == http.MethodPost:
		// Interface status, trap and syslog fires and the YANG-Push reset.
		f.journal.add(f.onPost[r.URL.Path]...)
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveScenario answers the load-test scenario endpoints as nl6 does: bare
// bodies and {"error": ...} refusals. The caller holds f.mu.
func (f *fakeNL6) serveScenario(w http.ResponseWriter, r *http.Request, body []byte) {
	refuse := func(code int, msg string) {
		w.WriteHeader(code)
		_, _ = fmt.Fprintf(w, `{"error":%q}`, msg)
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/v1/scenarios"), "/")
	if rest == "" && r.Method == http.MethodPost {
		f.scenario = &fakeScenario{id: fakeScenarioID, phase: "submitted"}
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprintf(w, `{"id":%q,"config_sha256":"abc"}`, fakeScenarioID)
		return
	}
	id, verb, _ := strings.Cut(rest, "/")
	if f.scenario == nil || id != f.scenario.id {
		refuse(http.StatusNotFound, "scenario not found")
		return
	}
	s := f.scenario
	terminal := s.phase == "stopped" || s.phase == "aborted" || s.phase == "canceled"
	switch r.Method + " " + verb {
	case "POST arm":
		if f.armConflict != "" {
			refuse(http.StatusConflict, f.armConflict)
			return
		}
		s.phase = "armed"
		_, _ = fmt.Fprintf(w, `{"id":%q,"phase":"armed","participants_armed":3,"excluded":[{"ip":"10.42.0.9","reason":"not_found"}],"excluded_total":1}`, s.id)
	case "POST start":
		if f.startConflict != "" {
			refuse(http.StatusConflict, f.startConflict)
			return
		}
		s.phase = "running"
		_, _ = fmt.Fprintf(w, `{"id":%q,"phase":"running"}`, s.id)
	case "POST stop":
		s.phase = "stopped"
		_, _ = fmt.Fprint(w, f.report)
	case "GET report":
		if !terminal {
			refuse(http.StatusConflict, "scenario is in phase "+s.phase+"; the report is available only after stop or abort")
			return
		}
		_, _ = fmt.Fprint(w, f.report)
	case "GET ":
		if f.statusFails {
			refuse(http.StatusInternalServerError, "boom")
			return
		}
		if len(f.statusScript) > 0 {
			s.phase, f.statusScript = f.statusScript[0], f.statusScript[1:]
		}
		_, _ = fmt.Fprintf(w, `{"id":%q,"phase":%q}`, s.id, s.phase)
	case "DELETE ":
		if s.phase == "running" {
			refuse(http.StatusConflict, "scenario is running")
			return
		}
		f.scenario = nil
		_, _ = fmt.Fprint(w, `{}`)
	default:
		refuse(http.StatusNotFound, "no such scenario route")
	}
}

// create adds device_count devices from start_ip, each echoing the export
// blocks of the request, after createDelay.
func (f *fakeNL6) create(w http.ResponseWriter, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onCreate != nil {
		f.onCreate()
	}
	if f.busyCreates > 0 {
		f.busyCreates--
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprint(w, `{"success":false,"message":"another batch is being created"}`)
		return
	}
	if f.conflict != "" {
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprintf(w, `{"success":false,"message":%q}`, f.conflict)
		return
	}
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.batchInProgress = true
	f.creates.Add(1)
	defer f.creates.Done()
	delay := f.createDelay
	f.mu.Unlock()
	time.Sleep(delay)
	f.mu.Lock()
	f.batchInProgress = false
	ip := netip.MustParseAddr(req["start_ip"].(string))
	n := int(req["device_count"].(float64))
	started := n - f.shortBatch
	for range started {
		d := map[string]any{"id": "dev-" + ip.String(), "ip": ip.String()}
		for _, k := range []string{"traps", "syslog", "yang_push"} {
			if v, ok := req[k]; ok {
				d[k] = v
			}
		}
		f.devices[ip.String()] = d
		ip = ip.Next()
	}
	f.journal.add(f.onPost["/api/v1/devices"]...)
	envelope(w, map[string]any{"created": started, "requested": n, "failed": n - started})
}

func envelope(w http.ResponseWriter, data any) {
	json.NewEncoder(w).Encode(map[string]any{"success": true, "message": "Success", "data": data})
}

// reset answers POST /api/v1/yangpush/reset as nl6 does, with a bare object
// that counts the streaming devices of the collector, or of every collector
// when the body names none. The caller holds f.mu.
func (f *fakeNL6) reset(w http.ResponseWriter, body []byte) {
	f.journal.add(f.onPost["/api/v1/yangpush/reset"]...)
	var req struct {
		Collector string `json:"collector"`
	}
	_ = json.Unmarshal(body, &req)
	n := 0
	for _, d := range f.devices {
		if yp, ok := d["yang_push"].(map[string]any); ok && (req.Collector == "" || yp["collector"] == req.Collector) {
			n++
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"collector": req.Collector, "devices_reset": n, "devices_deferred": 0})
}
