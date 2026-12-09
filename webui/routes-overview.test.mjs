import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const code = readFileSync(new URL("./static/assets/js/routes-overview.js", import.meta.url), "utf8");
const settle = () => new Promise(resolve => setImmediate(resolve));

function fixture(replies) {
    const nodes = new Map();
    const node = id => {
        if (!nodes.has(id)) nodes.set(id, {
            textContent: "—", addEventListener(_, fn) { this.click = fn; },
            setAttribute(key, value) { this[key] = value; }, removeAttribute(key) { delete this[key]; }
        });
        return nodes.get(id);
    };
    let redirected = 0;
    const document = { readyState: "complete", hidden: false, addEventListener() {}, getElementById: node };
    const window = {
        addEventListener() {}, setTimeout() { return 1; }, clearTimeout() {},
        BROrayUI: {
            async apiRequest(path) {
                if (path === "/api/session.cgi") return { user: "fixture" };
                assert.equal(path, "/api/routes/overview.cgi");
                return replies.shift();
            },
            toast() {}, redirectToLogin() { redirected++; }
        }
    };
    vm.runInNewContext(code, { window, document });
    return {
        refresh() { node("routes-overview-refresh").click(); },
        message: () => node("routes-overview-message").textContent,
        label: () => node("routes-overview-refresh-label").textContent,
        installed: () => node("routes-overview-catalog-installed").textContent,
        redirectCount: () => redirected,
        disabled: () => node("routes-overview-refresh")["aria-disabled"] === "true"
    };
}

const unavailable = { success: false, status: 503 };
const summary = installed => ({ success: true, data: { catalog: { total: 72, installed, attention: 0 } } });

test("first overview failure exposes retry and successful retry clears the error", async () => {
    const page = fixture([unavailable, summary(0)]);
    await settle();
    assert.equal(page.message(), "Не удалось получить обзор маршрутов.");
    assert.equal(page.label(), "Повторить запрос");
    assert.equal(page.installed(), "—");
    assert.equal(page.disabled(), false);
    page.refresh();
    await settle();
    assert.equal(page.label(), "Обновить состояние");
    assert.equal(page.installed(), "0");
});

test("failed refresh marks retained route counters stale until authoritative data returns", async () => {
    const page = fixture([summary(12), unavailable, summary(13)]);
    await settle();
    page.refresh();
    await settle();
    assert.match(page.message(), /^Данные устарели/);
    assert.equal(page.installed(), "12");
    page.refresh();
    await settle();
    assert.equal(page.message(), "Состояние маршрутов получено.");
    assert.equal(page.installed(), "13");
});

test("expired session redirects without replacing last counts with a fake empty overview", async () => {
    const page = fixture([summary(12), { success: false, status: 401 }]);
    await settle();
    page.refresh();
    await settle();
    assert.equal(page.redirectCount(), 1);
    assert.equal(page.installed(), "12");
});
