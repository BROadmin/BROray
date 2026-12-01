import {readFileSync} from "node:fs";
import test from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const code = readFileSync(new URL("./static/assets/js/recovery-console.js", import.meta.url), "utf8");
const storageKey = "broray.operator-recovery.nonce";
const absent = {status: 409, body: {ok: false, errorCode: "REQUEST_UNCONFIRMED"}};
const refused = {status: 409, body: {ok: false, errorCode: "RECOVERY_PLAN_NOT_ADMITTED"}};
const receipt = (nonce, phase) => ({status: 200, body: {ok: true, nonce, phase, terminal: true}});
const awaitInit = () => new Promise(setImmediate);

function openTab({byte = 1, startResponse = refused, statusResponse = absent, readPlan = true} = {}) {
    const calls = [];
    const storage = new Map();
    const elements = new Map();
    const get = id => {
        if (!elements.has(id)) elements.set(id, {hidden: true, addEventListener(event, fn) { this[event] = fn; }});
        return elements.get(id);
    };
    let now = 0;
    let plans = 0;
    vm.runInNewContext(code, {
        document: {getElementById: get}, AbortController,
        Date: {now() { return now; }},
        setTimeout(fn, delay) {
            if (delay === 3000) { now += 181000; setImmediate(fn); }
            return 1;
        },
        clearTimeout() {},
        window: {
            location: {origin: "https://router.test", replace() {}},
            confirm: () => true,
            sessionStorage: {
                getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value),
                removeItem: key => storage.delete(key)
            },
            crypto: {getRandomValues: bytes => bytes.fill(byte)}
        },
        async fetch(path, options) {
            const body = options.body && JSON.parse(options.body);
            calls.push([path, body]);
            let result;
            if (path.endsWith("recovery-start.cgi")) {
                if (startResponse instanceof Error) throw startResponse;
                result = startResponse;
            } else if (path.endsWith("recovery-status.cgi")) {
                result = typeof statusResponse === "function" ? statusResponse(body.nonce) : statusResponse;
            } else if (path.endsWith("recovery-plan.cgi")) {
                plans++;
                result = plans === 1 || readPlan
                    ? {status: 200, body: {ok: true, action: "servers:reserve-switch", requiresInterruption: true, planHash: (plans === 1 ? "a" : "b").repeat(64)}}
                    : {status: 503, body: {}};
            } else result = {status: 200, body: {success: true}};
            return {status: result.status, ok: result.status < 300, json: async () => result.body};
        }
    });
    return {
        get, storage,
        submissions: () => calls.filter(([path]) => path.endsWith("recovery-start.cgi")).map(([, body]) => body),
        reads: () => calls.filter(([path]) => path.endsWith("recovery-status.cgi")).map(([, body]) => body)
    };
}

test("two tabs retain their own receipts and do not silently submit a refreshed plan", async () => {
    const first = openTab();
    const second = openTab({byte: 2, startResponse: new Error("reply lost")});
    await awaitInit();
    await Promise.all([first.get("recovery-start").click(), second.get("recovery-start").click()]);
    assert.equal(first.storage.has(storageKey), false);
    assert.equal(second.storage.get(storageKey), "02".repeat(16));
    await Promise.all([first.get("recovery-refresh").click(), second.get("recovery-refresh").click()]);
    assert.equal(first.get("recovery-start").hidden, false);
    assert.equal(second.get("recovery-start").hidden, true);
    assert.equal(first.submissions().length, 1);
    assert.equal(second.submissions().length, 1);
    assert.equal(second.reads().every(({nonce}) => nonce === "02".repeat(16)), true);
});

for (const [label, statusResponse] of [
    ["unavailable receipt store", {status: 503, body: {ok: false, errorCode: "STATE_UNAVAILABLE"}}],
    ["receipt appeared", nonce => receipt(nonce, "recovery_required")]
]) {
    test(label + " keeps checking the original nonce", async () => {
        const page = openTab({statusResponse});
        await awaitInit();
        await page.get("recovery-start").click();
        assert.equal(page.storage.get(storageKey), "01".repeat(16));
        assert.equal(page.submissions().length, 1);
    });
}

test("a proved worker launch failure permits manual plan refresh", async () => {
    const page = openTab({startResponse: {status: 202, body: {ok: true}}, statusResponse: nonce => receipt(nonce, "worker_not_started")});
    await awaitInit();
    await page.get("recovery-start").click();
    assert.equal(page.storage.has(storageKey), false);
    await page.get("recovery-refresh").click();
    assert.equal(page.get("recovery-start").hidden, false);
    assert.equal(page.submissions().length, 1);
});
