/*
 * Copyright 2026 Ronny Trommer <ronny@no42.org>
 * SPDX-License-Identifier: Apache-2.0
 *
 * Node test for the console's delete actions. app_api.js is a
 * browser script that reads its collaborators (fetch, showAlert, setLoading,
 * renderDevices, confirm) from the global scope, so it is evaluated inside a
 * vm context whose globals are stubs. Run with `node app_api_delete.test.js`.
 *
 * What is pinned: a delete that answers an error still reloads the device
 * list. The server answers 404 for a device that is already gone and 500 when
 * the TUN teardown fails after it removed the device, so without a reload the
 * console kept showing a device that no longer exists until the 30 second
 * poll. A 409 (frozen fleet) removes nothing, and the reload shows that too.
 */
'use strict';
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const stale = [{ id: 'sim-1' }, { id: 'sim-2' }];

// loadAppApi evaluates app_api.js with a fake server. deleteStatus is the
// status every DELETE answers; listAfter is what GET /devices returns.
function loadAppApi({ deleteStatus, deleteMessage, listAfter, confirmed = true, listStatus = 200 }) {
    const alerts = [];
    const loading = [];
    const requests = [];
    let renders = 0;
    const json = (status, body) => ({
        ok: status >= 200 && status < 300,
        status,
        statusText: String(status),
        json: async () => body,
    });
    const ctx = {
        console: { log() {}, error() {} },
        document: { getElementById: () => null },
        window: {},
        fetch: async (url, options = {}) => {
            const method = options.method || 'GET';
            requests.push(method + ' ' + url);
            if (method === 'DELETE') {
                return deleteStatus === 200
                    ? json(200, { success: true, message: deleteMessage })
                    : json(deleteStatus, { success: false, message: deleteMessage });
            }
            if (url === '/api/v1/devices') {
                return listStatus === 200
                    ? json(200, { success: true, data: listAfter })
                    : json(listStatus, { success: false, message: 'list failed' });
            }
            throw new Error('unexpected request ' + method + ' ' + url);
        },
        showAlert: (message, type) => alerts.push({ message, type }),
        setLoading: (id, on) => loading.push({ id, on }),
        renderDevices: () => { renders++; },
        updateStats: () => {},
        confirm: () => confirmed,
        setTimeout,
        clearTimeout,
    };
    vm.createContext(ctx);
    const src = fs.readFileSync(path.join(__dirname, 'app_api.js'), 'utf8');
    vm.runInContext(src, ctx, { filename: 'app_api.js' });
    // The list the console shows before the delete.
    ctx.__stale = stale;
    vm.runInContext('devices = __stale.slice()', ctx);
    return {
        ctx, alerts, loading, requests,
        shown: () => vm.runInContext('devices.map((d) => d.id)', ctx),
        renders: () => renders,
    };
}

let checks = 0;

(async () => {
    // deleteDevice: every error status reloads the list, and the operator
    // still sees the server's message.
    for (const tc of [
        { status: 404, message: 'device sim-1 not found', listAfter: [{ id: 'sim-2' }], want: ['sim-2'] },
        { status: 500, message: 'delete TUN interface sim0: exit status 1', listAfter: [{ id: 'sim-2' }], want: ['sim-2'] },
        { status: 409, message: 'fleet membership is frozen by running scenario(s) s-000001: device create/delete is rejected until they finish', listAfter: stale, want: ['sim-1', 'sim-2'] },
    ]) {
        const app = loadAppApi({ deleteStatus: tc.status, deleteMessage: tc.message, listAfter: tc.listAfter });
        await app.ctx.deleteDevice('sim-1');
        assert.deepStrictEqual(app.requests, ['DELETE /api/v1/devices/sim-1', 'GET /api/v1/devices'],
            `deleteDevice ${tc.status}: requests`);
        assert.deepStrictEqual(app.shown(), tc.want, `deleteDevice ${tc.status}: devices shown after the reload`);
        assert.strictEqual(app.renders(), 1, `deleteDevice ${tc.status}: renders`);
        const errors = app.alerts.filter((a) => a.type === 'error');
        assert.strictEqual(errors.length, 1, `deleteDevice ${tc.status}: ${JSON.stringify(app.alerts)}`);
        assert.strictEqual(errors[0].message, 'Failed to delete device: ' + tc.message, `deleteDevice ${tc.status}: alert`);
        checks += 5;
    }

    // deleteDevice: a success reloads, as before.
    {
        const app = loadAppApi({ deleteStatus: 200, deleteMessage: 'Device sim-1 deleted', listAfter: [{ id: 'sim-2' }] });
        await app.ctx.deleteDevice('sim-1');
        assert.deepStrictEqual(app.requests, ['DELETE /api/v1/devices/sim-1', 'GET /api/v1/devices']);
        assert.deepStrictEqual(app.shown(), ['sim-2']);
        assert.deepStrictEqual(app.alerts, [{ message: 'Device sim-1 deleted', type: 'success' }]);
        checks += 3;
    }

    // deleteDevice: when the reload fails too, the delete error stays on
    // screen next to the reload error, and the stale list is kept.
    {
        const app = loadAppApi({ deleteStatus: 404, deleteMessage: 'device sim-1 not found', listStatus: 500 });
        await app.ctx.deleteDevice('sim-1');
        assert.deepStrictEqual(app.alerts.map((a) => a.type), ['error', 'error']);
        assert.strictEqual(app.alerts[0].message, 'Failed to delete device: device sim-1 not found');
        assert.ok(app.alerts[1].message.startsWith('Failed to load devices'), app.alerts[1].message);
        assert.deepStrictEqual(app.shown(), ['sim-1', 'sim-2']);
        checks += 4;
    }

    // deleteAllDevices: a 500 comes after the server cleared every device, a
    // 409 removes none. Both reload, and the spinner is turned off.
    for (const tc of [
        { status: 500, message: 'errors deleting devices: sim-1: stop failed', listAfter: [], want: [] },
        { status: 409, message: 'fleet membership is frozen by running scenario(s) s-000001: device create/delete is rejected until they finish', listAfter: stale, want: ['sim-1', 'sim-2'] },
    ]) {
        const app = loadAppApi({ deleteStatus: tc.status, deleteMessage: tc.message, listAfter: tc.listAfter });
        await app.ctx.deleteAllDevices();
        assert.deepStrictEqual(app.requests, ['DELETE /api/v1/devices', 'GET /api/v1/devices'],
            `deleteAllDevices ${tc.status}: requests`);
        assert.deepStrictEqual(app.shown(), tc.want, `deleteAllDevices ${tc.status}: devices shown after the reload`);
        const errors = app.alerts.filter((a) => a.type === 'error');
        assert.strictEqual(errors.length, 1, `deleteAllDevices ${tc.status}: ${JSON.stringify(app.alerts)}`);
        assert.strictEqual(errors[0].message, 'Failed to delete all devices: ' + tc.message, `deleteAllDevices ${tc.status}: alert`);
        const spinner = app.loading.filter((l) => l.id === 'deleteAllLoading');
        assert.deepStrictEqual(spinner[spinner.length - 1], { id: 'deleteAllLoading', on: false },
            `deleteAllDevices ${tc.status}: spinner left on`);
        checks += 5;
    }

    // deleteAllDevices: a second click during a running delete-all gets a 409
    // naming it. That is a warning, not a failure, and the reload shows what
    // the first delete-all has removed so far.
    {
        const app = loadAppApi({
            deleteStatus: 409,
            deleteMessage: 'device creation already in progress: a delete-all (DELETE /api/v1/devices, started 1.2s ago) holds the device-creation gate for the duration of its teardown; retry once it finishes',
            listAfter: [],
        });
        await app.ctx.deleteAllDevices();
        assert.deepStrictEqual(app.requests, ['DELETE /api/v1/devices', 'GET /api/v1/devices']);
        assert.deepStrictEqual(app.alerts,
            [{ message: 'A delete-all is already running. The devices are being removed.', type: 'warning' }]);
        assert.deepStrictEqual(app.shown(), []);
        checks += 3;
    }

    // deleteAllDevices: a declined confirmation sends nothing.
    {
        const app = loadAppApi({ deleteStatus: 200, deleteMessage: 'All devices deleted', listAfter: [], confirmed: false });
        await app.ctx.deleteAllDevices();
        assert.deepStrictEqual(app.requests, []);
        assert.deepStrictEqual(app.shown(), ['sim-1', 'sim-2']);
        checks += 2;
    }

    console.log(`app_api_delete.test.js: ${checks} checks passed`);
})().catch((e) => { console.error(e); process.exit(1); });
