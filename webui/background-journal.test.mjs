import fs from 'node:fs';
import vm from 'node:vm';
import assert from 'node:assert/strict';
import test from 'node:test';

test('one operations card refreshes status and exports the detailed journal on request', async () => {
    const html = fs.readFileSync(new URL('./static/broray.html', import.meta.url), 'utf8');
    const script = fs.readFileSync(new URL('./static/assets/js/background-operations.js', import.meta.url), 'utf8');
    const card = html.match(/<section[^>]*id="bg-journal-title"[^>]*>([\s\S]*?)<\/section>/)?.[1];
    assert.ok(card);
    for (const id of ['bg-list', 'bg-history', 'bg-refresh', 'bg-copy', 'bg-download']) assert.ok(card.includes(`id="${id}"`));
    assert.doesNotMatch(html, /id="(?:bg-journal|bg-events)"/);

    const elements = new Map();
    const requests = [];
    let copiedReport;
    let responseOK = true;
    const events = [
        {event: 'completed', operationType: 'subscription_update', source: 'SUBSCRIPTION_AUTO', result: 'success',
            timestamp: '2026-12-15T07:10:00Z', message: 'Операция завершена'},
        {event: 'phase_changed', message: 'Этап операции изменился'},
        {event: 'failed', operationType: 'dns_operation', source: 'USER', result: 'failure',
            timestamp: '2026-12-15T07:12:00Z', message: 'Операция завершилась с ошибкой'}
    ];
    function element(id) {
        if (!elements.has(id)) {
            elements.set(id, {
                hidden: false, dataset: {}, events: {}, children: [],
                addEventListener(name, callback) { this.events[name] = callback; },
                append(...items) { this.children.push(...items); },
                appendChild(item) { this.append(item); },
                replaceChildren(...items) { this.children = items; }
            });
        }
        return elements.get(id);
    }
    const history = element('bg-history-list');
    const status = element('bg-badge');
    const document = {
        readyState: 'complete', hidden: true, getElementById: element,
        addEventListener() {}, createElement() { return element(Symbol()); }
    };
    vm.runInNewContext(script, {
        document, AbortController, setTimeout, clearTimeout,
        navigator: {clipboard: {async writeText(value) { copiedReport = JSON.parse(value); }}},
        async fetch(url, options) {
            requests.push([url, options.method]);
            if (url.endsWith('/report.cgi')) return {ok: true, json: async () => ({reportKind: 'broray-diagnostics', complete: true, events})};
            return {ok: responseOK, json: async () => responseOK ? {complete: true, operations: [], queue: [
                {requestId: 'test-job', state: 'failed', type: 'dns_operation', source: 'USER', finishedAt: '2026-12-15T07:12:00Z'}
            ]} : {ok: false}};
        }
    });
    await new Promise(setImmediate);
    assert.equal(history.children.length, 1);
    assert.equal(history.children[0].children[0].textContent, 'DNS-over-TLS');
    element('bg-copy').events.click();
    await new Promise(setImmediate);
    assert.deepEqual(copiedReport.events.map(event => event.event), ['completed', 'phase_changed', 'failed']);
    responseOK = false;
    await element('bg-refresh').events.click();
    assert.equal(status.textContent, 'Нужно проверить состояние');
    assert.equal(history.children[0].children[0].textContent, 'DNS-over-TLS');
    assert.deepEqual(requests.map(([url]) => url), ['/api/operations/status.cgi', '/api/operations/report.cgi', '/api/operations/status.cgi']);
    assert.ok(requests.every(([, method]) => method === 'GET'));
});
