import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

const read = path => readFileSync(new URL("./static/" + path, import.meta.url), "utf8");

test("approved button icons exist in the embedded sprite and match their actions", () => {
    const sprite = read("assets/js/icons.js");
    for (const id of ["route-check", "route-restore", "download", "remove-circle"]) {
        assert.ok(sprite.includes('id=\\"icon-' + id + '\\"'), "missing SVG: " + id);
    }

    const xray = read("xray.html");
    assert.match(xray, /<button[^>]*data-icon="route-check"[^>]*id="xray-update-check"/);
    assert.match(xray, /id="xray-check-config"[^>]*data-icon="route-check"|data-icon="route-check"[^>]*id="xray-check-config"/);

    const keenetic = read("keenetic.html");
    for (const id of ["keenetic-web-access-enable", "keenetic-web-access-disable"]) {
        assert.match(keenetic, new RegExp('id="' + id + '"[^>]*data-icon="power"'));
    }
    assert.match(keenetic, /id="keenetic-check-udp"[^>]*data-icon="route-check"/);
    assert.match(read("premium-ip.html"), /id="premium-add"[^>]*>[\s\S]{0,80}Добавить в «Premium IP»/);
});

test("router resources retain the four native tiles and existing telemetry IDs", () => {
    const page = read("home.html");
    const resources = page.match(/<section class="ui-card home-resources"[\s\S]*?<\/section>/)?.[0];
    assert.ok(resources);
    assert.deepEqual([...resources.matchAll(/<h3[^>]*><span[^>]*><\/span>([^<]+)<\/h3>/g)].map(row => row[1]),
        ["Хранилище Entware", "Оперативная память", "Процессор", "Интернет (WAN)"]);
    for (const id of ["storage-meter", "memory-meter", "cpu-meter", "cores-list", "wan-download", "wan-upload"]) {
        assert.ok(resources.includes('id="home-resource-' + id + '"'));
    }
});
