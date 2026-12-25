/*
 * Copyright The nl6 Authors
 * SPDX-License-Identifier: Apache-2.0
 */

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client calls the REST API of one running nl6: the e2e kit endpoints (the
// send journal, the fleet snapshot and the startup flags) and the fleet,
// topology, interface and export controls a test drives. Every method returns
// an error that names the endpoint path; a failure the simulator explained
// carries its message.
type Client struct {
	baseURL string
	http    *http.Client
}

// journalPageSize is the most rows the client asks for in one journal read.
// nl6 may answer fewer, at its own cap, so paging ends on the header.
const journalPageSize = 10_000

// requestTimeout bounds one request. A variable so a test can shorten it.
var requestTimeout = 30 * time.Second

// createTimeout bounds a device POST. nl6 answers it only when the whole
// batch is done, which takes minutes on a large fleet.
const createTimeout = 10 * time.Minute

// NewClient returns a client for the nl6 REST API at baseURL, for example
// "http://127.0.0.1:8080".
func NewClient(baseURL string) *Client {
	return &Client{baseURL: strings.TrimSuffix(baseURL, "/"), http: &http.Client{}}
}

// JournalHeader is the journal state alongside a read of its rows.
type JournalHeader struct {
	Recording   bool   `json:"recording"`
	StartedAt   string `json:"started_at,omitempty"`
	StartSeq    uint64 `json:"start_seq"`
	Capacity    int    `json:"capacity"`
	FirstSeq    uint64 `json:"first_seq"`
	NextSeq     uint64 `json:"next_seq"`
	DroppedRows uint64 `json:"dropped_rows"`
}

// Row is the record of one send, as the journal reports it.
type Row struct {
	Seq       uint64 `json:"seq"`
	Time      string `json:"time"`
	Device    string `json:"device"`
	SysName   string `json:"sys_name"`
	Protocol  string `json:"protocol"`
	Collector string `json:"collector"`
	Cause     string `json:"cause"`
	Outcome   string `json:"outcome"`
	ID        RowID  `json:"id"`
}

// RowID carries the identity fields of one send (docs/reference/send-journal.md,
// "Identity fields"). A field that does not apply to the row's protocol is
// absent, and stays absent when the row is encoded again.
type RowID struct {
	Entry          string         `json:"entry,omitempty"`
	TrapOID        string         `json:"trap_oid,omitempty"`
	AppName        string         `json:"app_name,omitempty"`
	MsgID          string         `json:"msgid,omitempty"`
	Facility       *int           `json:"facility,omitempty"`
	Severity       *int           `json:"severity,omitempty"`
	SubscriptionID *uint32        `json:"subscription_id,omitempty"`
	Kind           string         `json:"kind,omitempty"`
	MessageID      *uint32        `json:"message_id,omitempty"`
	Interfaces     []RowInterface `json:"interfaces,omitempty"`
}

// RowInterface is one interface a send names. The statuses are empty when
// the send carries no interface state event.
type RowInterface struct {
	IfIndex     int    `json:"if_index"`
	IfName      string `json:"if_name"`
	AdminStatus string `json:"admin_status,omitempty"`
	OperStatus  string `json:"oper_status,omitempty"`
}

// JournalStart clears the journal and starts recording. The returned header
// is the baseline: its StartSeq is the seq the first row of the run gets.
func (c *Client) JournalStart(ctx context.Context) (JournalHeader, error) {
	return c.journalSwitch(ctx, true)
}

// JournalStop stops recording and keeps the rows readable.
func (c *Client) JournalStop(ctx context.Context) (JournalHeader, error) {
	return c.journalSwitch(ctx, false)
}

func (c *Client) journalSwitch(ctx context.Context, enabled bool) (JournalHeader, error) {
	var h JournalHeader
	err := c.do(ctx, http.MethodPost, "/api/v1/journal", map[string]bool{"enabled": enabled}, &h)
	return h, err
}

// JournalSince returns every row with seq greater than since, oldest first,
// reading as many pages as that takes, and the header of the last read.
func (c *Client) JournalSince(ctx context.Context, since uint64) (JournalHeader, []Row, error) {
	var all []Row
	for {
		var page struct {
			Header JournalHeader `json:"header"`
			Rows   []Row         `json:"rows"`
		}
		path := fmt.Sprintf("/api/v1/journal?since=%d&limit=%d", since, journalPageSize)
		if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return JournalHeader{}, nil, err
		}
		all = append(all, page.Rows...)
		if len(page.Rows) == 0 {
			return page.Header, all, nil
		}
		since = page.Rows[len(page.Rows)-1].Seq
		if since+1 >= page.Header.NextSeq {
			return page.Header, all, nil
		}
	}
}

// Snapshot returns the fleet snapshot exactly as nl6 sent its data member.
// It is raw because the runner copies it on and reads nothing from it.
func (c *Client) Snapshot(ctx context.Context) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.do(ctx, http.MethodGet, "/api/v1/snapshot", nil, &raw)
	return raw, err
}

// Flags returns the value each reported flag started nl6 with, keyed by name
// without the leading dash.
func (c *Client) Flags(ctx context.Context) (map[string]string, error) {
	var out struct {
		Flags map[string]string `json:"flags"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/flags", nil, &out)
	return out.Flags, err
}

// Version returns the simulator version, for example "v0.42.0".
func (c *Client) Version(ctx context.Context) (string, error) {
	var out struct {
		Version string `json:"version"`
	}
	err := c.bare(ctx, http.MethodGet, "/api/v1/version", nil, &out)
	return out.Version, err
}

// Fidelity reports whether the fleet is silent now, by -fidelity or by a
// runtime switch.
func (c *Client) Fidelity(ctx context.Context) (silent bool, err error) {
	var out struct {
		Silent bool `json:"silent"`
	}
	err = c.do(ctx, http.MethodGet, "/api/v1/fidelity", nil, &out)
	return out.Silent, err
}

// Device is one device of the fleet, with as much of its record as the
// runner reads.
type Device struct {
	ID       string          `json:"id"`
	IP       string          `json:"ip"`
	Traps    json.RawMessage `json:"traps"`
	Syslog   json.RawMessage `json:"syslog"`
	YangPush json.RawMessage `json:"yang_push"`
}

// Exports reports whether the device carries the export block for a journal
// protocol: trap, syslog or yang-push.
func (d Device) Exports(protocol string) bool {
	block := map[string]json.RawMessage{"trap": d.Traps, "syslog": d.Syslog, "yang-push": d.YangPush}[protocol]
	return len(block) > 0 && string(block) != "null"
}

// ListDevices returns every device of the fleet.
func (c *Client) ListDevices(ctx context.Context) ([]Device, error) {
	var out []Device
	err := c.do(ctx, http.MethodGet, "/api/v1/devices", nil, &out)
	return out, err
}

// CreateDevices posts one create request body unchanged. A batch that nl6
// accepted but could not fully start is an error. When another batch is in
// progress, retryAfter on the error says how long to wait.
func (c *Client) CreateDevices(ctx context.Context, body map[string]any) error {
	var out struct {
		Created   int `json:"created"`
		Requested int `json:"requested"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/devices", body, &out); err != nil {
		return err
	}
	if out.Created != out.Requested {
		return fmt.Errorf("POST /api/v1/devices: created %d of %d devices", out.Created, out.Requested)
	}
	return nil
}

// CreateBatchInProgress reports whether nl6 is creating a device batch now.
// A batch goes on after the client that posted it gave up.
func (c *Client) CreateBatchInProgress(ctx context.Context) (bool, error) {
	var out struct {
		InProgress bool `json:"create_batch_in_progress"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/status", nil, &out)
	return out.InProgress, err
}

// DeleteDevice deletes the device with the ID ListDevices reports.
func (c *Client) DeleteDevice(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/devices/"+url.PathEscape(id), nil, nil)
}

// AddLinks adds topology links, each in the shape POST /api/v1/topology takes.
func (c *Client) AddLinks(ctx context.Context, links []map[string]any) error {
	_, err := c.send(ctx, http.MethodPost, "/api/v1/topology", map[string]any{"links": links})
	return err
}

// SetOperStatus sets the link of one interface: status is up, down or testing
// in any case. A positive revertAfter makes nl6 restore the previous state
// after it.
func (c *Client) SetOperStatus(ctx context.Context, ip string, ifIndex int, status string, revertAfter time.Duration) error {
	return c.setInterfaceStatus(ctx, ip, ifIndex, "oper-status", status, revertAfter)
}

// SetAdminStatus sets the admin status of one interface, as SetOperStatus
// sets the link.
func (c *Client) SetAdminStatus(ctx context.Context, ip string, ifIndex int, status string, revertAfter time.Duration) error {
	return c.setInterfaceStatus(ctx, ip, ifIndex, "admin-status", status, revertAfter)
}

func (c *Client) setInterfaceStatus(ctx context.Context, ip string, ifIndex int, leaf, status string, revertAfter time.Duration) error {
	body := map[string]string{"status": strings.ToUpper(status)}
	if revertAfter > 0 {
		body["duration"] = revertAfter.String()
	}
	_, err := c.send(ctx, http.MethodPost, fmt.Sprintf("/api/v1/devices/%s/interfaces/%d/%s", url.PathEscape(ip), ifIndex, leaf), body)
	return err
}

// FireTrap sends the named trap catalog entry from one device now. overrides
// replaces template fields of its varbinds, for example {"IfIndex": "3"}.
func (c *Client) FireTrap(ctx context.Context, ip, name string, overrides map[string]string) error {
	body := map[string]any{"name": name}
	if len(overrides) > 0 {
		body["varbindOverrides"] = overrides
	}
	_, err := c.send(ctx, http.MethodPost, "/api/v1/devices/"+url.PathEscape(ip)+"/trap", body)
	return err
}

// FireSyslog sends the named syslog catalog entry from one device now.
// overrides replaces template fields, as for FireTrap.
func (c *Client) FireSyslog(ctx context.Context, ip, name string, overrides map[string]string) error {
	body := map[string]any{"name": name}
	if len(overrides) > 0 {
		body["templateOverrides"] = overrides
	}
	_, err := c.send(ctx, http.MethodPost, "/api/v1/devices/"+url.PathEscape(ip)+"/syslog", body)
	return err
}

// YangPushReset makes every device that streams to collector send its start
// burst again; an empty collector means every streaming device. It returns
// how many devices nl6 asked, and how many of those send the burst later
// because they may not speak now.
func (c *Client) YangPushReset(ctx context.Context, collector string) (reset, deferred int, err error) {
	var body any // no body at all is how nl6 reads "every device"
	if collector != "" {
		body = map[string]string{"collector": collector}
	}
	var out struct {
		Reset    int `json:"devices_reset"`
		Deferred int `json:"devices_deferred"`
	}
	err = c.bare(ctx, http.MethodPost, "/api/v1/yangpush/reset", body, &out)
	return out.Reset, out.Deferred, err
}

// SubmitScenario posts a scenario spec and returns the ID nl6 gave it. The
// scenario endpoints answer bare objects, with no envelope.
func (c *Client) SubmitScenario(ctx context.Context, spec map[string]any) (id string, err error) {
	var out struct {
		ID string `json:"id"`
	}
	err = c.bare(ctx, http.MethodPost, "/api/v1/scenarios", spec, &out)
	return out.ID, err
}

// ArmScenario resolves the scenario's participants and returns how many
// took part and how many were excluded. nl6 answers 409 when the scenario is
// not in a phase that can arm.
func (c *Client) ArmScenario(ctx context.Context, id string) (armed, excluded int, err error) {
	var out struct {
		Armed    int `json:"participants_armed"`
		Excluded int `json:"excluded_total"`
	}
	err = c.bare(ctx, http.MethodPost, scenarioPath(id, "/arm"), nil, &out)
	return out.Armed, out.Excluded, err
}

// StartScenario opens the scenario's window now and freezes the fleet.
func (c *Client) StartScenario(ctx context.Context, id string) error {
	return c.bare(ctx, http.MethodPost, scenarioPath(id, "/start"), nil, nil)
}

// StopScenario closes a running scenario's window early.
func (c *Client) StopScenario(ctx context.Context, id string) error {
	return c.bare(ctx, http.MethodPost, scenarioPath(id, "/stop"), nil, nil)
}

// ScenarioStatus returns the lifecycle phase: submitted, armed, running,
// stopped, canceled or aborted.
func (c *Client) ScenarioStatus(ctx context.Context, id string) (phase string, err error) {
	var out struct {
		Phase string `json:"phase"`
	}
	err = c.bare(ctx, http.MethodGet, scenarioPath(id, ""), nil, &out)
	return out.Phase, err
}

// ScenarioReport returns the report of a finished scenario exactly as nl6 sent
// it, because the runner copies it on and reads nothing from it.
func (c *Client) ScenarioReport(ctx context.Context, id string) (json.RawMessage, error) {
	return c.send(ctx, http.MethodGet, scenarioPath(id, "/report"), nil)
}

// DeleteScenario removes a scenario that is not running.
func (c *Client) DeleteScenario(ctx context.Context, id string) error {
	return c.bare(ctx, http.MethodDelete, scenarioPath(id, ""), nil, nil)
}

func scenarioPath(id, tail string) string {
	return "/api/v1/scenarios/" + url.PathEscape(id) + tail
}

// bare is do for an endpoint that answers a plain object, with no envelope.
func (c *Client) bare(ctx context.Context, method, path string, reqBody, out any) error {
	body, err := c.send(ctx, method, path, reqBody)
	if err != nil || out == nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s %s: %w", method, pathOnly(path), err)
	}
	return nil
}

// do calls an enveloped endpoint, {"success","message","data"}, and decodes
// the data member into out, which may be nil when the data is not needed. A
// non-2xx status or success=false is an error.
func (c *Client) do(ctx context.Context, method, path string, reqBody, out any) error {
	body, err := c.send(ctx, method, path, reqBody)
	if err != nil {
		return err
	}
	var env struct {
		Success bool            `json:"success"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("%s %s: %w", method, pathOnly(path), err)
	}
	if !env.Success {
		return fmt.Errorf("%s %s: %s", method, pathOnly(path), env.Message)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("%s %s: %w", method, pathOnly(path), err)
	}
	return nil
}

// send makes one request under its timeout and returns the body of a 2xx
// answer. Any other status is an error carrying the envelope message when the
// body has one.
func (c *Client) send(ctx context.Context, method, path string, reqBody any) ([]byte, error) {
	timeout := requestTimeout
	if method == http.MethodPost && path == "/api/v1/devices" {
		timeout = createTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var r io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, r)
	if err != nil {
		return nil, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, pathOnly(path), err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, pathOnly(path), err)
	}
	if resp.StatusCode/100 != 2 {
		e := &statusError{endpoint: method + " " + pathOnly(path), status: resp.Status}
		// An envelope says "message"; the fire and interface endpoints answer
		// some refusals with {"error": ...} instead.
		var msg struct {
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		if json.Unmarshal(body, &msg) == nil {
			e.message = cmp.Or(msg.Message, msg.Error)
		}
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			// Capped so the multiplication cannot overflow; an hour is past
			// any retry budget of the runner.
			e.retryAfter = time.Duration(min(s, 3600)) * time.Second
		}
		return nil, e
	}
	return body, nil
}

// statusError is a non-2xx answer.
type statusError struct {
	endpoint   string // "POST /api/v1/devices"
	status     string // "409 Conflict"
	message    string // what nl6 explained, if it did
	retryAfter time.Duration
}

func (e *statusError) Error() string {
	if e.message == "" {
		return e.endpoint + ": " + e.status
	}
	return e.endpoint + ": " + e.status + ": " + e.message
}

// retryAfter reports how long nl6 asked the caller to wait before it repeats
// a refused request. nl6 asks that only of a request that collided with a
// device batch in progress, so ok means "retry when the batch is done".
func retryAfter(err error) (wait time.Duration, ok bool) {
	var e *statusError
	if errors.As(err, &e) && e.retryAfter > 0 {
		return e.retryAfter, true
	}
	return 0, false
}

// pathOnly drops the query so an error names the endpoint, not the cursor.
func pathOnly(path string) string {
	if u, err := url.Parse(path); err == nil {
		return u.Path
	}
	return path
}
