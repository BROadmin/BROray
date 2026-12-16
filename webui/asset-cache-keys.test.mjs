import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFileSync, readdirSync } from "node:fs";
import { test } from "node:test";

const root = new URL("./static/", import.meta.url);
const assets = [
    "assets/css/allpage.css",
    "assets/css/routing-policy.css",
    "assets/css/route-card.css",
    "assets/css/servers-cards.css",
    "assets/css/subscriptions-cards.css",
    "assets/css/setup-wizard.css",
    "assets/css/approved-layout.css",
    "assets/css/background-operations.css",
    "assets/js/common.js",
    "assets/js/app-shell.js",
    "assets/js/dialogs.js",
    "assets/js/broray.js",
    "assets/js/recovery-console.js",
    "assets/js/route-card.js",
    "assets/js/routes-overview.js",
    "assets/js/routes-catalog.js",
    "assets/js/routes-custom-page.js",
    "assets/js/routing-policy-client.js",
    "assets/js/routing-policy-page.js",
    "assets/js/premium-domain.js",
    "assets/js/xray.js",
];
const pages = readdirSync(root).filter(name => name.endsWith(".html"));

test("updated assets use content-specific cache keys on every page that references them", () => {
    const uses = new Map(assets.map(asset => [asset, 0]));
    const expected = new Map(assets.map(asset => {
        const digest = createHash("sha256").update(readFileSync(new URL(asset, root))).digest("hex");
        return [asset, "/" + asset + "?v=" + digest.slice(0, 16)];
    }));

    for (const page of pages) {
        const html = readFileSync(new URL(page, root), "utf8");
        for (const [, reference] of html.matchAll(/\b(?:src|href)=["'](\/assets\/[^"']+)["']/g)) {
            const asset = reference.split("?")[0].slice(1);
            if (expected.has(asset)) {
                assert.equal(reference, expected.get(asset), page + " uses a stale cache key for " + asset);
                uses.set(asset, uses.get(asset) + 1);
            }
        }
    }
    for (const [asset, count] of uses) assert.ok(count > 0, asset + " must be referenced");
});

test("the server script preserves its WebUI revision and has a content cache key", () => {
    const asset = "assets/js/servers.js";
    const digest = createHash("sha256").update(readFileSync(new URL(asset, root))).digest("hex").slice(0, 16);
    const page = readFileSync(new URL("servers.html", root), "utf8");
    const reference = page.match(/\/assets\/js\/servers\.js\?([^"]+)/)?.[1];
    assert.ok(reference, "servers.html loads the server script");
    const query = new URLSearchParams(reference.replaceAll("&amp;", "&"));
    assert.match(query.get("v"), /^WebUI-.+-c\d+$/);
    assert.equal(query.get("content"), digest);
});

test("the servers page loads current action icons and their completion UI", () => {
    const asset = "assets/js/icons.js";
    const bytes = readFileSync(new URL(asset, root));
    const digest = createHash("sha256").update(bytes).digest("hex").slice(0, 16);
    const page = readFileSync(new URL("servers.html", root), "utf8");
    const reference = page.match(/\/assets\/js\/icons\.js\?([^"]+)/)?.[1];
    assert.ok(reference, "servers.html loads the icon loader");
    const query = new URLSearchParams(reference.replaceAll("&amp;", "&"));
    assert.equal(query.get("content"), digest);
    const completionBytes = readFileSync(new URL("assets/js/servers-completion.js", root));
    const completionKey = createHash("sha256").update(completionBytes).digest("hex").slice(0, 16);
    assert.ok(page.includes(`/assets/js/servers-completion.js?v=WebUI-3.5.9-c7&amp;content=${completionKey}"`));
    const inline = JSON.parse(bytes.toString("utf8").match(/var SPRITE_MARKUP = ("(?:[^"\\]|\\.)*");/)[1]);
    const standalone = readFileSync(new URL("assets/icons/broray-icons.svg", root), "utf8");
    for (const id of ["icon-info", "icon-refresh-clockwise", "icon-power", "icon-stopwatch"]) {
        const symbol = new RegExp(`<symbol id="${id}"[\\s\\S]*?<\\/symbol>`);
        assert.ok(symbol.test(inline), id);
        assert.equal(inline.match(symbol)[0], standalone.match(symbol)?.[0].replaceAll("\r\n", "\n"));
    }
});

test("the subscriptions page loads current card code and inline icons", () => {
    const page = readFileSync(new URL("subscriptions.html", root), "utf8");
    for (const asset of ["icons.js", "subscriptions.js"]) {
        const digest = createHash("sha256").update(readFileSync(new URL("assets/js/" + asset, root))).digest("hex").slice(0, 16);
        const reference = page.split('/assets/js/' + asset + '?')[1]?.split('"')[0];
        assert.ok(reference, asset);
        assert.equal(new URLSearchParams(reference.replaceAll("&amp;", "&")).get("content"), digest);
    }
});
