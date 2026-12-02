import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readFileSync, readdirSync } from "node:fs";
import { test } from "node:test";

const root = new URL("./static/", import.meta.url);
const assets = [
    "assets/css/allpage.css",
    "assets/css/routing-policy.css",
    "assets/css/setup-wizard.css",
    "assets/js/common.js",
    "assets/js/broray.js",
    "assets/js/recovery-console.js",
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
