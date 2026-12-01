import fs from 'node:fs';
import vm from 'node:vm';
import assert from 'node:assert/strict';
import test from 'node:test';

const read = path => fs.readFileSync(new URL(path, import.meta.url), 'utf8');

test('reserve recovery links to the real, expanded diagnostics panel', async () => {
    const servers = read('./static/servers.html');
    const broray = read('./static/broray.html');
    assert.match(servers, /id="reserve-operator-recovery"[^>]*href="\/recovery\.html\?from=servers"[^>]*>Восстановить работу/);
    assert.match(read('./static/recovery.html'), /id="recovery-start"[^>]*>Восстановить работу/);
    const link = servers.match(/id="reserve-diagnostics-link"[^>]*><a href="([^"]+)"/);
    assert.ok(link);
    const target = new URL(link[1], 'http://router.test');
    assert.equal(target.pathname, '/broray.html');
    assert.match(broray, new RegExp('id="' + target.hash.slice(1) + '"'));
    assert.match(broray, /id="bg-download"/);

    const elements = new Map();
    const element = id => {
        if (!elements.has(id)) elements.set(id, {
            hidden: true, attributes: {},
            addEventListener(name, callback) { this[name] = callback; },
            setAttribute(name, value) { this.attributes[name] = value; },
            append() {}, appendChild() {}, replaceChildren() {}
        });
        return elements.get(id);
    };
    const document = {
        location: {hash: target.hash}, hidden: true, readyState: 'complete',
        getElementById: element, createElement: () => element(Symbol()), addEventListener() {}
    };
    vm.runInNewContext(read('./static/assets/js/background-operations.js'), {
        document, setTimeout, clearTimeout, AbortController,
        async fetch() { return {ok: true, json: async () => ({ok: true, complete: true, operations: [], queue: [], events: []})}; }
    });
    await new Promise(setImmediate);
    assert.equal(element('bg-journal').hidden, false);
    assert.equal(element('bg-journal-toggle').attributes['aria-expanded'], 'true');
    element('bg-journal-toggle').click();
    assert.equal(element('bg-journal').hidden, true);
});
