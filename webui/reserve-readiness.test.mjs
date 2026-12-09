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

test("reserve readiness shows deferred and partial results during one automatic retry", async () => {
    const elements = new Map(), events = new Map();
    const element = id => {
        if (!elements.has(id)) elements.set(id, {
            addEventListener() {},
            replaceChildren(...children) { this.children = children; },
            setAttribute(key, value) { this[key] = value; },
        });
        return elements.get(id);
    };
    const revision = "a".repeat(64);
    let report = {revision, requestId: "q-" + "0".repeat(32), status: "deferred", retryPending: true,
        nodes: [{serverId: "main", status: "skipped", reason: "busy"},
                {serverId: "spare", status: "skipped", reason: "busy"}]};
    const ui = {
        async apiRequest(url) {
            assert.equal(url, "/api/servers/reserve-status.cgi");
            return {settings: {schemaVersion: 1, enabled: true, configured: true,
                primaryServerId: "main", backupServerIds: ["spare"], revision},
                activeServerId: "main", autoSwitchEnabled: false, paused: false,
                recoveryRequired: false, checking: false, readiness: report};
        },
        hasQueuedRequest() { return false; },
        readReserveModeRequest() { return null; },
    };
    runInNewContext(read("assets/js/servers-reserve.js"), {
        document: {readyState: "complete", getElementById: element, createElement: () => ({}),
            addEventListener(name, callback) { events.set(name, callback); }},
        window: {BROrayUI: ui}, AbortController, setTimeout, clearTimeout, setInterval() {},
    });
    await new Promise(setImmediate);
    const button = element("reserve-readiness-check");
    const summary = element("reserve-readiness-status");
    const nodes = element("reserve-readiness-results");
    assert.match(summary.textContent, /Проверка отложена/);
    assert.match(summary.textContent, /после освобождения очереди/);
    assert.equal(button["aria-busy"], "true");
    assert.equal(nodes.children.length, 2);

    report = {...report, status: "partial", retryPending: false,
        nodes: [{serverId: "main", status: "available"}, report.nodes[1]]};
    events.get("visibilitychange")();
    await new Promise(setImmediate);
    assert.match(summary.textContent, /Не все серверы удалось проверить/);
    assert.doesNotMatch(summary.textContent, /Повторим/);
    assert.equal(button["aria-busy"], "false");
    assert.match(nodes.children[0].textContent, /Доступен/);
    assert.match(nodes.children[1].textContent, /Пропущено/);
});


function readinessFixture(initial) {
    const elements = new Map(), pendingReads = [];
    const el = (id) => {
        if (!elements.has(id)) elements.set(id, {
            listeners: new Map(),
            addEventListener(name, callback) { this.listeners.set(name, callback); },
            replaceChildren(...children) { this.children = children; },
            setAttribute(key, value) { this[key] = value; },
        });
        return elements.get(id);
    };
    const revision = "a".repeat(64), requestId = "q-" + "0".repeat(32);
    const status = (readiness) => ({
        settings: {schemaVersion: 1, enabled: true, configured: true,
            primaryServerId: "main", backupServerIds: ["spare"], revision},
        activeServerId: "main", autoSwitchEnabled: false, paused: false,
        recoveryRequired: false, checking: false, readiness,
    });
    let started = false;
    const ui = {
        apiRequest(url) {
            assert.equal(url, "/api/servers/reserve-status.cgi");
            if (!started) {
                started = true;
                return Promise.resolve(status(initial && {...initial, revision, requestId}));
            }
            return new Promise((resolve, reject) => {
                pendingReads.push({complete: (value) => resolve(status(value)), reject});
            });
        },
        followQueued(url, key, listener) {
            assert.equal(url, "/api/servers/reserve-readiness.cgi");
            listener({requestId, state: "completed"});
            return Promise.resolve();
        },
        hasQueuedRequest() { return false; },
        readReserveModeRequest() { return null; },
    };
    const window = {BROrayUI: ui};
    runInNewContext(read("assets/js/servers-reserve.js"), {
        document: {readyState: "complete", getElementById: el, createElement: () => ({}), addEventListener() {}},
        window, AbortController, setTimeout, clearTimeout, setInterval() {},
    });
    return {el, pendingReads, requestId, revision,
        refresh: () => window.BROrayReserve.refreshAutomationMode(),
        click: () => el("reserve-readiness-check").listeners.get("click")(),
    };
}

const settle = () => new Promise(setImmediate);

test("reserve readiness ignores a superseded result read in either response order", async () => {
    const {el, pendingReads, requestId, revision, refresh, click} = readinessFixture();
    await settle();
    const report = {revision, requestId, status: "completed", retryPending: false,
        nodes: [{serverId: "main", status: "available"}, {serverId: "spare", status: "available"}]};
    const message = el("reserve-readiness-status"), nodes = el("reserve-readiness-results");
    for (const [first, second] of [[1, 0], [0, 1]]) {
        click();
        refresh();
        assert.equal(pendingReads.length, 2);
        const replies = pendingReads.splice(0);
        replies[first].complete(report);
        await settle();
        assert.doesNotMatch(message.textContent, /Не удалось прочитать/);
        replies[second].complete(report);
        await settle();
        assert.equal(message.hidden, true);
        assert.equal(nodes.children.length, 2);
    }
});

test("reserve readiness recovers from a real status error when the matching report arrives", async () => {
    const {el, pendingReads, requestId, revision, refresh, click} = readinessFixture();
    await settle();
    click();
    pendingReads.shift().reject(new Error("Fixture status failure"));
    await settle();
    const message = el("reserve-readiness-status");
    assert.match(message.textContent, /Не удалось прочитать/);
    const report = {revision, requestId, status: "completed", retryPending: false,
        nodes: [{serverId: "main", status: "available"}]};
    refresh();
    pendingReads.shift().complete({...report, requestId: "q-" + "1".repeat(32)});
    await settle();
    assert.match(message.textContent, /Результат проверки недоступен/);
    assert.equal(el("reserve-readiness-results").hidden, true);

    refresh();
    pendingReads.shift().complete(report);
    await settle();
    assert.equal(message.hidden, true);
    assert.match(el("reserve-readiness-results").children[0].textContent, /Доступен/);
});

test("reserve readiness offers a manual retry after deferral expires", async () => {
    const {el, pendingReads, requestId, revision, refresh} = readinessFixture({
        status: "deferred", retryPending: true, nodes: [{serverId: "main", status: "skipped", reason: "busy"}],
    });
    await settle();
    const button = el("reserve-readiness-check"), message = el("reserve-readiness-status");
    assert.equal(button.disabled, true);
    assert.match(message.textContent, /после освобождения очереди/);
    refresh();
    pendingReads.shift().complete({revision, requestId, status: "deferred", retryPending: false,
        nodes: [{serverId: "main", status: "skipped", reason: "busy"}]});
    await settle();
    assert.equal(button.disabled, false);
    assert.match(message.textContent, /Запустите проверку снова/);
    assert.doesNotMatch(message.textContent, /Выполняется другая операция/);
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
