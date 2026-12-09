const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const path = require("node:path");
const {test} = require("node:test");
const vm = require("node:vm");

const scripts = path.resolve(__dirname, "../../webui/static/assets/js");

function homeRoutes(data) {
    const nodes = new Map();
    const window = {};
    const document = {getElementById(id) {
        if (!nodes.has(id)) nodes.set(id, {});
        return nodes.get(id);
    }};
    const original = readFileSync(path.join(scripts, "home.js"), "utf8").replace(/\r\n/g, "\n");
    const start = "    initialize();\n})();";
    assert.ok(original.includes(start));
    vm.runInNewContext(original.replace(start, "    window.renderRoutes = renderRoutes;\n})();"), {window, document});
    window.renderRoutes(data);
    return {status: nodes.get("home-routes-status"), count: nodes.get("home-routes-count").textContent,
        message: nodes.get("home-routes-main").textContent};
}

test("installed IP sets are healthy when other sets are left uninstalled", () => {
    const result = homeRoutes({availableBundles: 15, installedBundles: 13, recordedInstalledBundles: 13,
        updatesAvailableCount: 0, health: {severity: "ok"}});
    assert.equal(result.status.className, "home-card-status status-success");
    assert.equal(result.count, "13");
    assert.match(result.message, /готовых и собственных IP-наборов: 13/);
});

test("no installed IP sets is neutral, including an empty catalog", () => {
    const result = homeRoutes({availableBundles: 0, installedBundles: 0, recordedInstalledBundles: 0,
        updatesAvailableCount: 0, health: {severity: "ok"}});
    assert.equal(result.status.className, "home-card-status status-neutral");
    assert.equal(result.status.textContent, "Нет установленных IP-наборов");
    assert.equal(result.count, "0");
});

test("an installed set out of sync with Keenetic still requires attention", () => {
    const result = homeRoutes({availableBundles: 15, installedBundles: 0, recordedInstalledBundles: 1,
        actionRequired: true, health: {severity: "warning"}});
    assert.equal(result.status.className, "home-card-status status-warning");
    assert.equal(result.status.textContent, "Требуется внимание");
    assert.equal(result.count, "0 · записано 1");
});
