import fs from 'node:fs';
import vm from 'node:vm';
import assert from 'node:assert/strict';
import test from 'node:test';

const code = fs.readFileSync(new URL('./static/assets/js/routing-policy-page.js', import.meta.url), 'utf8');
const flush = () => new Promise(setImmediate);
const previewPath = '/api/routes/native-domain-preview.cgi';
const applyPath = '/api/routes/native-domain-apply.cgi';

async function fixture({recoverFails = false} = {}) {
    const elements = new Map(), requests = [], notifications = [], timers = new Map();
    let timerId = 0, postGate, readGate, busy = false;
    const suspend = () => {
        let release;
        const wait = new Promise(resolve => { release = resolve; });
        return {wait, release};
    };
    let document;
    class Element {
        constructor(tag) { this.tagName = tag; }
        children = [];
        events = {};
        attributes = {};
        dataset = {};
        text = '';
        get textContent() { return this.text + this.children.map(x => x.textContent).join(''); }
        set textContent(value) { this.text = value; this.children = []; }
        append(...items) { this.children.push(...items); }
        replaceChildren(...items) { this.children = items; this.text = ''; }
        setAttribute(name, value) { this.attributes[name] = value; }
        addEventListener(name, callback) { this.events[name] = callback; }
        click() { if (!this.disabled) return this.events.click?.call(this); }
        focus() { document.activeElement = this; }
        showModal() { this.open = true; }
        close() { this.open = false; this.events.close?.call(this); }
    }
    const fixed = id => {
        if (!elements.has(id)) elements.set(id, Object.assign(new Element('div'), {id}));
        return elements.get(id);
    };
    const find = (node, id) => node.id === id ? node : node.children.map(child => find(child, id)).find(Boolean);
    const dynamic = id => [...elements.values()].map(item => find(item, id)).find(Boolean);
    document = {
        body: {dataset: {page: 'routes-domains'}},
        getElementById: id => dynamic(id) || fixed(id),
        createElement: tag => new Element(tag),
        createTextNode: text => Object.assign(new Element('#text'), {text}),
        querySelectorAll: () => [],
        addEventListener() {}
    };
    const own = {id: 'own-demo', name: 'Свой список', domains: ['domain:own.example', 'full:one.example']};
    const state = {policy: {state: {rules: [own]}}};
    const makePreview = id => ({id, sourceRevision: id === own.id ? 'own' : 'rev',
        sourceSHA256: 'a'.repeat(64), domains: [id === own.id ? 'own.example' : 'service.example'],
        skipped: id === own.id ? [{value: 'full:one.example', reason: 'keenetic-includes-subdomains'}] : []});
    const states = {
        chatgpt: {phase: 'enabled', preview: makePreview('chatgpt')},
        'own-demo': {phase: 'enabled', preview: makePreview('own-demo')}
    };
    const envelope = data => ({success: true, data});
    const client = {snapshot: () => state, refresh: async () => {}, refreshSchedule: async () => {}};
    const window = {
        location: {origin: 'http://fixture.test'}, addEventListener() {},
        BROrayPolicy: {createClient: () => client},
        BROrayUI: {
            toast(message, type) { notifications.push({message, type}); },
            async apiRequest(path, options) {
                requests.push({path, ...options});
                if (path === '/api/session.cgi') return {user: 'admin'};
                if (path === applyPath && options?.method !== 'POST') {
                    if (readGate) {
                        const gate = readGate;
                        readGate = null;
                        const snapshot = JSON.parse(JSON.stringify(states));
                        await gate.wait;
                        return envelope({states: snapshot, busy: false});
                    }
                    return envelope({states, busy});
                }
                if (path === applyPath && postGate) {
                    const gate = postGate;
                    postGate = null;
                    await gate.wait;
                }
                if (path === applyPath && options.body.action === 'recover' && recoverFails) {
                    throw Object.assign(new Error('Интерфейс не подтверждён.'), {status: 409, code: 'NATIVE_DOMAIN_INTERFACE_UNCONFIRMED'});
                }
                if (path === applyPath && options.body.action === 'cancel') {
                    delete states[options.body.id];
                    return envelope({phase: 'disabled'});
                }
                if (path === applyPath) return envelope({phase: 'enabled'});
                if (path === previewPath && !options) return envelope({
                    presets: [{id: 'chatgpt', name: 'ChatGPT'}, {id: 'facebook', name: 'Facebook'},
                        {id: 'service-ozon', name: 'Ozon', russian: true}],
                    pendingPresets: [{id: 'service-wechat', name: 'WeChat'},
                        {id: 'service-vtb', name: 'ВТБ Онлайн', russian: true}]
                });
                if (path === previewPath) return envelope(makePreview(JSON.parse(options.body).id));
                throw new Error('Unexpected request ' + path);
            }
        }
    };
    vm.runInNewContext(code, {document, window, AbortController,
        setTimeout(callback, ms) { timers.set(++timerId, {callback, ms}); return timerId; },
        clearTimeout(id) { timers.delete(id); }});
    await flush();
    return {fixed, dynamic, requests, notifications, makePreview, states,
        nextRead() { readGate = suspend(); return readGate.release; },
        nextPost() { postGate = suspend(); return postGate.release; },
        setBusy(value) { busy = value; },
        fire(ms) {
            const found = [...timers].find(([, timer]) => timer.ms === ms);
            assert.ok(found, `missing timeout ${ms}`);
            timers.delete(found[0]);
            return found[1].callback();
        }};
}

test('ready and own cards keep their main actions visible and open details outside the grid', async () => {
    const h = await fixture();
    for (const id of ['chatgpt', 'facebook', 'own-demo']) {
        assert.ok(h.dynamic('native-preview-' + id));
        assert.ok(h.dynamic('native-apply-' + id));
    }
    h.dynamic('native-preview-own-demo').click();
    await flush();
    assert.equal(h.fixed('policy-domain-dialog').open, true);
    const contents = h.fixed('policy-domain-dialog-content').textContent;
    assert.match(contents, /own\.example/);
    assert.match(contents, /Пропущенные правила/);
    assert.match(contents, /full:one\.example/);
    assert.doesNotMatch(h.fixed('policy-own').textContent, /full:one\.example/);
    assert.equal(h.fixed('policy-domain-dialog-confirm').hidden, true);
    h.fixed('policy-domain-dialog').close();
    assert.equal(h.requests.filter(x => x.path === applyPath && x.method === 'POST').length, 0);
});

test('enabling a disabled domain list requires its preview and explicit confirmation', async () => {
    const h = await fixture();
    assert.equal(h.dynamic('native-apply-facebook').textContent, 'Включить');
    h.dynamic('native-apply-facebook').click();
    await flush();
    assert.equal(h.fixed('policy-domain-dialog').open, true);
    assert.equal(h.fixed('policy-domain-dialog-confirm').disabled, false);
    assert.match(h.fixed('policy-domain-dialog-content').textContent, /service\.example/);
    assert.equal(h.requests.filter(x => x.path === applyPath && x.method === 'POST').length, 0);
    h.fixed('policy-domain-dialog-confirm').click();
    await flush();
    const applied = h.requests.filter(x => x.path === applyPath && x.method === 'POST');
    assert.equal(applied.length, 1);
    assert.equal(JSON.stringify(applied[0].body), JSON.stringify({
        id: 'facebook', action: 'enable', sourceRevision: 'rev', sourceSHA256: 'a'.repeat(64)
    }));
});

test('Russian service divider and pending cards preserve ready service actions', async () => {
    const h = await fixture();
    const cards = h.fixed('policy-presets').children;
    assert.deepEqual(cards.map(child => child.attributes['data-domain-preset'] || child.textContent), [
        'chatgpt', 'facebook', 'service-wechat', 'Российские сервисы через VPN', 'service-vtb', 'service-ozon'
    ]);
    assert.equal(h.dynamic('native-apply-service-ozon').textContent, 'Включить');
    assert.match(cards[2].textContent, /WeChat.*Готовится/);
    assert.match(cards[4].textContent, /ВТБ Онлайн.*Готовится/);
    assert.equal(h.dynamic('native-apply-service-wechat'), undefined);
    assert.equal(h.dynamic('native-apply-service-vtb'), undefined);
    assert.doesNotMatch(fs.readFileSync(new URL('./static/routes-domains.html', import.meta.url), 'utf8'),
        /default-access-status|GitHub, сайт BROray и impDomain через VPN/);
});

test('an operation changing in Keenetic invalidates the open confirmation', async () => {
    const h = await fixture();
    h.dynamic('native-apply-chatgpt').click();
    await flush();
    assert.equal(h.fixed('policy-domain-dialog-confirm').disabled, false);
    h.states.chatgpt = {phase: 'removing', preview: h.makePreview('chatgpt')};
    await h.fixed('policy-refresh').click();
    assert.equal(h.fixed('policy-domain-dialog-confirm').disabled, true);
    h.fixed('policy-domain-dialog-confirm').click();
    assert.equal(h.requests.filter(x => x.path === applyPath && x.method === 'POST').length, 0);
});

test('a repeated interface confirmation failure offers cancellation from the same card', async () => {
    const h = await fixture({recoverFails: true});
    h.states.facebook = {phase: 'creating', preview: h.makePreview('facebook')};
    h.fixed('policy-refresh').click();
    await flush();
    assert.equal(h.dynamic('native-apply-facebook').textContent, 'Завершить применение');
    for (let attempt = 0; attempt < 2; attempt++) {
        h.dynamic('native-apply-facebook').click();
        h.fixed('policy-domain-dialog-confirm').click();
        await flush();
        assert.equal(h.notifications.at(-1)?.type, 'error');
        assert.match(h.notifications.at(-1)?.message, /Отмените установку в карточке/);
    }
    h.dynamic('native-cancel-facebook').click();
    assert.equal(h.fixed('policy-domain-dialog-confirm').textContent, 'Отменить установку');
    assert.match(h.fixed('policy-domain-dialog-message').textContent, /удалит оставшиеся записи этого списка/);
    h.fixed('policy-domain-dialog-confirm').click();
    await flush();
    const changes = h.requests.filter(x => x.path === applyPath && x.method === 'POST');
    assert.deepEqual(changes.map(change => change.body.action), ['recover', 'recover', 'cancel']);
    assert.equal(JSON.stringify(changes[2].body), JSON.stringify({id: 'facebook', action: 'cancel'}));
    assert.equal(h.notifications.at(-1)?.type, 'success');
    assert.doesNotMatch(h.fixed('policy-presets').textContent, /Отменить установку/);
    assert.equal(h.dynamic('native-apply-facebook').textContent, 'Включить');
});

test('a late GET cannot replace the state confirmed after an install', async () => {
    const h = await fixture();
    const releaseRead = h.nextRead();
    const earlyRead = h.fixed('policy-refresh').click();
    h.dynamic('native-apply-facebook').click();
    await flush();
    h.fixed('policy-domain-dialog-confirm').click();
    h.states.facebook = {phase: 'enabled', preview: h.makePreview('facebook')};
    await flush();
    assert.equal(h.dynamic('native-apply-facebook').textContent, 'Отключить');
    releaseRead();
    await earlyRead;
    assert.equal(h.dynamic('native-apply-facebook').textContent, 'Отключить');
});

test('lost response checks the backend lock, can refresh, and never repeats POST', async () => {
    const h = await fixture();
    const releasePost = h.nextPost();
    h.dynamic('native-apply-facebook').click();
    await flush();
    h.fixed('policy-domain-dialog-confirm').click();
    h.setBusy(true);
    h.fire(40000);
    await flush();
    assert.equal(h.dynamic('native-apply-chatgpt').disabled, true);
    h.states.facebook = {phase: 'enabled', preview: h.makePreview('facebook')};
    h.setBusy(false);
    await h.fixed('policy-refresh').click();
    assert.equal(h.dynamic('native-apply-facebook').textContent, 'Отключить');
    assert.equal(h.dynamic('native-apply-chatgpt').disabled, false);
    releasePost();
    await flush();
    assert.equal(h.requests.filter(x => x.path === applyPath && x.method === 'POST').length, 1);
});

test('a timed-out action with a confirmed idle backend leaves the original state', async () => {
    const h = await fixture();
    const releasePost = h.nextPost();
    h.dynamic('native-apply-facebook').click();
    await flush();
    h.fixed('policy-domain-dialog-confirm').click();
    h.fire(40000);
    await flush();
    assert.equal(h.dynamic('native-apply-facebook').textContent, 'Включить');
    assert.equal(h.dynamic('native-apply-facebook').disabled, false);
    releasePost();
    await flush();
    assert.equal(h.requests.filter(x => x.path === applyPath && x.method === 'POST').length, 1);
});

test('unavailable readback marks the card unknown and blocks blind mutation', async () => {
    const h = await fixture();
    h.states.chatgpt.phase = 'unknown';
    await h.fixed('policy-refresh').click();
    assert.match(h.fixed('policy-presets').textContent, /Статус недоступен/);
    assert.equal(h.dynamic('native-apply-chatgpt').disabled, true);
    h.states.chatgpt.phase = 'unconfirmed';
    await h.fixed('policy-refresh').click();
    assert.match(h.fixed('policy-presets').textContent, /Не подтверждён/);
    assert.equal(h.dynamic('native-apply-chatgpt').disabled, false);
});
