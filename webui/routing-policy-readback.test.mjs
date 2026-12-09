import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {test} from "node:test";
import {setImmediate as flush} from "node:timers/promises";
import {runInNewContext} from "node:vm";

const code = readFileSync(new URL("./static/assets/js/routing-policy-client.js", import.meta.url), "utf8");
const receiptKey = "broray.policy.queue.v1";
const oldNonce = "a".repeat(32);
const nextNonce = "b".repeat(32);
const policy = {revision:"1".repeat(64), busy:false, pending:false, state:{schemaVersion:1,rules:[]}};
const schedule = {revision:"2".repeat(64), enabled:false, attempts:{}};
const envelope = data => ({success:true, data});
const completed = nonce => ({ok:true, requestId:`q-${nonce}`, state:"completed"});

function barrier() {
    let release;
    const promise = new Promise(resolve => { release = resolve; });
    return {promise, release};
}

function fixture(api, initialReceipt) {
    const window = {};
    runInNewContext(code, {window, AbortController, setTimeout, clearTimeout});
    const entries = new Map(initialReceipt ? [[receiptKey, JSON.stringify({nonce:initialReceipt})]] : []);
    const storage = {getItem: key => entries.get(key), setItem: (key, value) => entries.set(key, value), removeItem: key => entries.delete(key)};
    const client = window.BROrayPolicy.createClient({api, storage, nonce:() => nextNonce});
    return {client, stored:() => JSON.parse(entries.get(receiptKey) || "null")};
}

test("simultaneous refreshes recover a prior job once and preserve the next receipt", async () => {
    const observed = barrier();
    const oldResponse = barrier();
    const submitted = barrier();
    const newResponse = barrier();
    let oldReads = 0;
    const {client, stored} = fixture(async (url, options) => {
        if (url.endsWith("/status.cgi")) {
            assert.equal(options.body.nonce, oldNonce);
            if (++oldReads === 1) {
                observed.release();
                await oldResponse.promise;
            }
            return completed(oldNonce);
        }
        assert.ok(url.endsWith("/policy.cgi"));
        if (options.method === "GET") return envelope(policy);
        assert.equal(options.headers["X-BROray-Nonce"], nextNonce);
        submitted.release();
        await newResponse.promise;
        return envelope(completed(nextNonce));
    }, oldNonce);

    const earlier = client.refresh();
    await observed.promise;
    const duplicate = client.refresh();
    await flush();
    if (oldReads === 1) oldResponse.release();
    await duplicate;

    const next = client.change({operation:"geo-check", id:"geodata"});
    await submitted.promise;
    oldResponse.release();
    await earlier;
    const retainedDuringWrite = stored();
    newResponse.release();
    await next;

    assert.equal(retainedDuringWrite?.nonce, nextNonce, "an older completion erased the live operation receipt");
    assert.equal(oldReads, 1, "two refreshes observed the same saved receipt separately");
    assert.equal(stored(), null, "the completed new receipt was not cleared");
});

test("schedule controls stay fenced across the confirmed readback and independent policy render", async () => {
    const readbackStarted = barrier();
    const readback = barrier();
    let current = schedule;
    let posts = 0;
    const {client} = fixture(async (url, options) => {
        if (url.endsWith("/policy.cgi")) return envelope(policy);
        assert.ok(url.endsWith("/geodata-schedule.cgi"));
        if (options.method === "GET") {
            if (posts) {
                readbackStarted.release();
                await readback.promise;
            }
            return envelope(current);
        }
        posts++;
        if (options.body.expectedRevision !== current.revision) throw Object.assign(new Error("stale"), {status:409});
        current = {...current, enabled:options.body.enabled, revision:"3".repeat(64)};
        return envelope(current);
    });

    await client.refreshSchedule();
    const first = client.setSchedule(true);
    await readbackStarted.promise;
    await client.refresh();
    const busyDuringRender = client.snapshot().scheduleBusy;
    const second = client.setSchedule(false).then(() => null, error => error);
    await flush();
    readback.release();
    await first;
    const retryError = await second;

    assert.equal(posts, 1, "active readback permitted a second write with the stale revision");
    assert.equal(busyDuringRender, true);
    assert.match(retryError?.message || "", /Сначала обновите настройку/);
    assert.equal(client.snapshot().scheduleBusy, false);
    assert.equal(client.snapshot().schedule.revision, current.revision);
    assert.equal(client.snapshot().schedule.enabled, true);
});

test("schedule keeps confirmed data and refuses a repeat when readback fails", async () => {
    const updated = {...schedule, enabled:true, revision:"3".repeat(64)};
    let readFails = false;
    let posts = 0;
    const {client} = fixture(async (url, options) => {
        assert.ok(url.endsWith("/geodata-schedule.cgi"));
        if (options.method === "POST") {
            posts++;
            readFails = true;
            return envelope(updated);
        }
        if (readFails) throw new Error("readback unavailable");
        return envelope(posts ? updated : schedule);
    });
    await client.refreshSchedule();
    await assert.rejects(client.setSchedule(true), /readback unavailable/);
    const unconfirmed = client.snapshot();
    assert.equal(unconfirmed.scheduleBusy, false);
    assert.equal(unconfirmed.scheduleUncertain, true);
    assert.equal(unconfirmed.schedule.revision, schedule.revision);
    await assert.rejects(client.setSchedule(false), /Сначала обновите настройку/);
    assert.equal(posts, 1);
    readFails = false;
    await client.refreshSchedule();
    assert.equal(client.snapshot().schedule.revision, updated.revision);
    assert.equal(client.snapshot().scheduleUncertain, false);
});

test("a policy refresh started before an edit cannot replace its confirmed state", async () => {
    const oldReadStarted = barrier();
    const oldRead = barrier();
    const updated = {...policy, revision:"4".repeat(64)};
    let reads = 0;
    const {client} = fixture(async (url, options) => {
        assert.ok(url.endsWith("/policy.cgi"));
        if (options.method === "POST") {
            assert.equal(options.body.expectedRevision, policy.revision);
            return envelope(updated);
        }
        if (++reads === 2) {
            oldReadStarted.release();
            await oldRead.promise;
            return envelope(policy);
        }
        return envelope(reads > 2 ? updated : policy);
    });
    await client.refresh();
    const previous = client.refresh();
    await oldReadStarted.promise;
    await client.change({operation:"enabled", id:"fixture", enabled:true});
    oldRead.release();
    await previous;
    assert.equal(client.snapshot().policy.revision, updated.revision);
    assert.equal(client.snapshot().uncertain, false);
});
