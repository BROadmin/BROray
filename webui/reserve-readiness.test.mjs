import {readFileSync} from "node:fs";
import assert from "node:assert/strict";
import {test} from "node:test";
import {runInNewContext} from "node:vm";

const read = (path) => readFileSync(new URL("./static/" + path, import.meta.url), "utf8");

test("reserve readiness has a distinct action from reading reserve status", () => {
    const page = read("servers.html");
    const client = read("assets/js/servers-reserve.js");
    assert.match(page, /id="reserve-readiness-check"/);
    assert.match(client, /\/api\/servers\/reserve-readiness\.cgi/);
    assert.match(client, /\/api\/servers\/reserve-status\.cgi/);
});

test("pending subscription recovery remains cancellable with an incomplete roster", async () => {
    const elements = new Map();
    const createElement = () => ({
        listeners: new Map(),
        addEventListener(event, callback) { this.listeners.set(event, callback); },
        replaceChildren() {},
        setAttribute() {},
    });
    const element = (id) => {
        if (!elements.has(id)) elements.set(id, createElement());
        return elements.get(id);
    };
    const received = [];
    const revision = "a".repeat(64);
    let pending = true;
    const ui = {
        async apiRequest(url) {
            assert.equal(url, "/api/servers/reserve-status.cgi");
            return {settings: {schemaVersion: 1, enabled: false, configured: false,
                primaryServerId: "", backupServerIds: ["spare"], revision},
                sourceRearmPending: pending, activeServerId: "active", autoSwitchEnabled: false,
                paused: false, recoveryRequired: false, checking: false};
        },
        hasQueuedRequest() { return false; },
        readReserveModeRequest() { return null; },
        async followReserveMode(enabled, expectedRevision, onResult) {
            received.push({enabled, expectedRevision});
            pending = false;
            await onResult({state: "completed"});
        },
        toast() { assert.fail("successful cancel should not warn"); },
    };
    runInNewContext(read("assets/js/servers-reserve.js"), {
        document: {readyState: "complete", getElementById: element, createElement, addEventListener() {}},
        window: {BROrayUI: ui, BROrayDialogs: {async confirm({title}) {
            assert.match(title, /Отменить восстановление/);
            return true;
        }}},
        AbortController, setTimeout, clearTimeout, setInterval() {},
    });
    await new Promise(setImmediate);
    const toggle = element("reserve-enabled");
    assert.equal(toggle.checked, true);
    assert.equal(toggle.disabled, false);
    assert.match(element("server-automation-mode").textContent, /ожидает восстановления/);
    toggle.checked = false;
    await toggle.listeners.get("change")();
    assert.deepEqual(received, [{enabled: false, expectedRevision: revision}]);
    assert.equal(toggle.checked, false);
    assert.equal(toggle.disabled, true);
});
