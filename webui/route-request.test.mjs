import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {test} from "node:test";
import {runInNewContext} from "node:vm";

const source = readFileSync(new URL("./static/assets/js/common.js", import.meta.url), "utf8");
const endpoint = "/api/routes/overview.cgi";

function routesRequest(fetch, signal) {
    const window = {};
    runInNewContext(source, {window, fetch, DOMException});
    return window.BROrayUI.apiRequest(endpoint, {signal});
}

test("an aborted route response body preserves the cancellation reason", async () => {
    const abort = new DOMException("The operation was aborted", "AbortError");
    await assert.rejects(routesRequest(async () => ({
        ok: true,
        status: 200,
        json: async () => { throw abort; }
    })), error => error === abort);
});

test("an aborted signal classifies a generic body-read failure as cancellation", async () => {
    const controller = new AbortController();
    await assert.rejects(routesRequest(async () => ({
        ok: true,
        status: 200,
        json: async () => {
            controller.abort();
            throw new TypeError("Failed to fetch");
        }
    }), controller.signal), error => error === controller.signal.reason);
});

test("a malformed route response and an API error preserve their own codes", async () => {
    await assert.rejects(routesRequest(async () => new Response("{", {status: 200})), error =>
        error.code === "HTTP_RESPONSE_INVALID" && error.status === 200);
    await assert.rejects(routesRequest(async () => Response.json({error: "SESSION_REQUIRED"}, {status: 401})), error =>
        error.code === "SESSION_REQUIRED" && error.status === 401);
});
