import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import vm from "node:vm";

const source = fs.readFileSync(new URL("./static/assets/js/routing-policy-page.js", import.meta.url), "utf8");
const flush = () => new Promise(setImmediate);

async function fixture(savedRules = []) {
    const elements = new Map(), writes = [], notices = [];
    class Element {
        constructor(tag) { this.tag = tag; }
        children = [];
        handlers = {};
        textContent = "";
        value = "";
        get lastChild() { return this.children.at(-1); }
        get selectedOptions() { return this.children.filter(option => option.value === this.value); }
        setAttribute() {}
        focus() {}
        append(...nodes) { this.children.push(...nodes); }
        replaceChildren() { this.children = []; }
        addEventListener(name, fn) { this.handlers[name] = fn; }
        fire(name) { if (!this.disabled) return this.handlers[name]?.call(this); }
    }
    const find = (element, id) => element.id === id ? element : element.children.map(child => find(child, id)).find(Boolean);
    const byId = id => {
        const found = [...elements.values()].map(element => find(element, id)).find(Boolean);
        if (found) return found;
        if (!elements.has(id)) elements.set(id, Object.assign(new Element("div"), {id}));
        return elements.get(id);
    };
    const document = {body: {dataset: {page: "routes-blocking"}}, getElementById: byId,
        createElement: tag => new Element(tag), addEventListener() {}};
    const policy = {state: {rules: structuredClone(savedRules)}};
    const schedule = {enabled: false, attempts: {}, applyRevision: "first", applyAtUTC: ""};
    const state = {policy, schedule};
    let update;
    const client = {
        snapshot: () => structuredClone(state),
        async refresh() { update(this.snapshot()); },
        async refreshSchedule() { update(this.snapshot()); },
        async change(m) {
            writes.push(m);
            if (m.operation === "geo-upsert") {
                const key = m.kind === "geoip" ? "countryCodes" : "geoSiteTags";
                policy.state.rules.push({id: m.id, name: m.name, action: "deny", enabled: false, [key]: m.tags});
            } else if (m.operation === "action" || m.operation === "enabled") {
                policy.state.rules.find(rule => rule.id === m.id)[m.operation] = m[m.operation];
            }
            update(this.snapshot());
        },
        async setSchedule(enabled) { schedule.enabled = enabled; update(this.snapshot()); },
        async setApplyTime(time, revision) {
            assert.equal(revision, schedule.applyRevision);
            schedule.applyAtUTC = time;
            schedule.applyRevision = "next";
            update(this.snapshot());
        }
    };
    const window = {
        addEventListener() {},
        BROrayUI: {apiRequest: async () => ({user: "fixture"}), toast: (...notice) => notices.push(notice)},
        BROrayPolicy: {createClient({onChange}) { update = onChange; return client; }}
    };
    vm.runInNewContext(source, {document, window, setTimeout: () => 0, clearTimeout() {}});
    await flush();
    return {byId, writes, notices, policy, schedule};
}

test("blocking page creates and enables a filter and saves the independent UTC schedule", async () => {
    const f = await fixture();
    const filter = f.byId("action-filter-ads");
    filter.value = "direct";
    filter.fire("change");
    await flush();
    const toggle = f.byId("switch-filter-ads");
    toggle.checked = true;
    toggle.fire("change");
    await flush();
    assert.deepEqual(f.writes.map(write => write.operation), ["geo-upsert", "action", "enabled"]);
    assert.equal(f.policy.state.rules[0].action, "direct");
    assert.equal(f.byId("switch-filter-ads").checked, true);
    const daily = f.byId("policy-daily");
    daily.checked = true;
    await daily.fire("change");
    const time = f.byId("policy-geo-apply-time");
    time.value = "09:45";
    time.fire("input");
    await f.byId("policy-geo-apply-save").fire("click");
    assert.equal(f.schedule.enabled, true);
    assert.equal(f.schedule.applyAtUTC, "09:45");
    assert.equal(f.byId("policy-geo-apply-save").disabled, true);
});

test("attempt to add the same country keeps the error visible in the page", async () => {
    const f = await fixture([{id: "geoip-fi", name: "Финляндия", enabled: false, action: "deny", countryCodes: ["fi"]}]);
    f.byId("policy-country").value = "fi";
    f.byId("policy-add-country").fire("click");
    await flush();
    assert.equal(f.writes.length, 0);
    assert.equal(f.notices.at(-1)?.[1], "error");
    assert.match(f.byId("policy-message").textContent, /Это правило уже добавлено/);
});

test("the country picker shows the Czech flag and saves the country name and code", async () => {
    const f = await fixture();
    const picker = f.byId("policy-country");
    const option = picker.children.find(item => item.value === "cz");
    const czechFlag = String.fromCodePoint(0x1f1e8, 0x1f1ff);
    assert.equal(option.label, option.textContent + " " + czechFlag);
    picker.value = "cz";
    f.byId("policy-add-country").fire("click");
    await flush();
    assert.equal(f.writes[0].name, option.textContent);
    assert.equal(f.writes[0].tags.join(","), "cz");
    const heading = f.byId("policy-geoip").children[0].children[0].children[0];
    assert.equal(heading.textContent, option.textContent);
    assert.equal(heading.children[0]?.textContent, czechFlag);
});

test("country rules display each assigned flag once and ignore invalid codes", async () => {
    const f = await fixture([
        {id: "group", name: "Группа", countryCodes: ["CZ", "cz", "sk", "ZZ", "S1", "ſK"], action: "deny"},
        {id: "invalid", name: "Старый список", countryCodes: ["ZZ"], action: "deny"},
        {id: "labeled", name: "🇨🇿 Чехия", countryCodes: ["CZ"], action: "deny"},
        {id: "malformed", name: "Некорректный список", countryCodes: "CZ", action: "deny"},
        {id: "category", name: "Категория", geoSiteTags: ["cz"], action: "deny"}
    ]);
    const countryHeadings = f.byId("policy-geoip").children.map(card => card.children[0].children[0]);
    assert.equal(countryHeadings[0].children[0]?.textContent, "🇨🇿 🇸🇰");
    assert.equal(countryHeadings[1].children.length, 0);
    assert.equal(countryHeadings[2].children.length, 0);
    assert.equal(countryHeadings[3].children.length, 0);
    assert.equal(f.byId("policy-geosite").children[0].children[0].children[0].children.length, 0);
});

test("an existing conflicting filter displays its error without changing the saved rule", async () => {
    const f = await fixture([{id: "filter-telemetry", name: "Свой список", enabled: false, action: "deny", domains: ["example.test"]}]);
    const filter = f.byId("switch-filter-telemetry");
    filter.checked = true;
    filter.fire("change");
    await flush();
    assert.equal(f.writes.length, 0);
    assert.equal(f.byId("switch-filter-telemetry").checked, false);
    assert.match(f.byId("policy-message").textContent, /Идентификатор набора уже занят/);
});
