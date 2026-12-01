import fs from 'node:fs';
import vm from 'node:vm';
import assert from 'node:assert/strict';
import test from 'node:test';

test('pending fence keeps the recovery button visible with no running owner', async()=>{
 const script=fs.readFileSync(new URL('./static/assets/js/background-operations.js',import.meta.url),'utf8');
 const elements=new Map();
 const el=id=>{if(!elements.has(id))elements.set(id,{hidden:false,attributes:{},events:{},addEventListener(n,f){this.events[n]=f},setAttribute(n,v){this.attributes[n]=v},append(){},appendChild(){},replaceChildren(){}});return elements.get(id)};
 const document={readyState:'complete',hidden:true,getElementById:el,addEventListener(){},createElement(){return el(Symbol())}};
 vm.runInNewContext(script,{document,AbortController,setTimeout,clearTimeout,async fetch(){return {ok:true,json:async()=>({ok:true,complete:true,globalFence:'managed_stale',operations:[],queue:[],events:[]})}}});
 await new Promise(setImmediate);
 assert.equal(el('bg-recover').hidden,false,'pending owner has no visible recovery action');
});

const consoleScript = fs.readFileSync(new URL('./static/assets/js/recovery-console.js', import.meta.url), 'utf8');
const storageKey = 'broray.operator-recovery.nonce';
const planHash = 'f'.repeat(64);

function openRecoveryConsole({store = new Map(), confirmation = true, available = true} = {}) {
 const elements = new Map();
 const requests = [];
 const element = id => {
  if (!elements.has(id)) elements.set(id, {
   hidden: true,
   addEventListener(name, callback) { this[name] = callback; }
  });
  return elements.get(id);
 };
 let statusChecks = 0;
 const window = {
  location: {origin: 'http://router.test', replace() {}},
  confirm: () => confirmation,
  crypto: {getRandomValues: bytes => bytes.fill(171)},
  sessionStorage: {
   getItem: key => store.get(key),
   setItem: (key, value) => store.set(key, value),
   removeItem: key => store.delete(key)
  }
 };
 vm.runInNewContext(consoleScript, {
  document: {getElementById: element},
  window,
  AbortController,
  clearTimeout,
  setTimeout: (callback, delay) => delay === 3000 ? setImmediate(callback) : setTimeout(callback, delay),
  async fetch(path, options) {
   const payload = options.body ? JSON.parse(options.body) : null;
   requests.push({path, payload, headers: options.headers});
   let body;
   if (path === '/api/recovery/status.cgi') {
    body = {success: true, data: {recoveryRequired: true, nextStep: 'Сохраните отчёт.'}};
   } else if (path.endsWith('/recovery-plan.cgi')) {
    if (!available) return {ok: false, status: 409, json: async () => ({ok: false})};
    body = {ok: true, action: 'servers:reserve-mode', planHash, requiresInterruption: true};
   } else if (path.endsWith('/recovery-start.cgi')) {
    assert.equal(store.get(storageKey), payload.nonce);
    throw new Error('Connection interrupted after admission');
   } else {
    assert.ok(path.endsWith('/recovery-status.cgi'));
    if (++statusChecks === 1 && requests.some(request => request.path.endsWith('/recovery-start.cgi'))) {
     throw new Error('Service restarting');
    }
    body = {ok: true, nonce: payload.nonce, terminal: true, phase: 'confirmed', operationConfirmed: true};
   }
   return {ok: true, status: 200, json: async () => body};
  }
 });
 return {element, requests, store};
}

test('management recovery checks the same receipt when the admission reply is lost', async () => {
 const {element, requests} = openRecoveryConsole();
 await new Promise(setImmediate);
 assert.equal(element('recovery-start').hidden, false);
 assert.match(element('recovery-state').textContent, /VPN может ненадолго прерваться/);
 assert.equal(requests[0].path, '/api/operations/recovery-plan.cgi');
 assert.equal(requests.filter(request => request.path === '/api/recovery/status.cgi').length, 0);
 await element('recovery-start').click();
 const writes = requests.filter(request => request.path.endsWith('/recovery-start.cgi'));
 const checks = requests.filter(request => request.path.endsWith('/recovery-status.cgi'));
 assert.equal(writes.length, 1);
 assert.equal(checks.length, 2);
 const nonce = 'ab'.repeat(16);
 assert.deepEqual(writes[0].payload, {nonce, planHash, confirmInterruption: true});
 assert.equal(writes[0].headers['X-BROray-Request'], 'operations');
 for (const check of checks) assert.deepEqual(check.payload, {nonce});
 assert.equal(element('recovery-home').hidden, false);
 assert.match(element('recovery-state').textContent, /Восстановление операции подтверждено/);
});

test('reloading the management console observes an existing receipt without submitting', async () => {
 const nonce = 'ba'.repeat(16);
 const {element, requests, store} = openRecoveryConsole({store: new Map([[storageKey, nonce]])});
 await new Promise(setImmediate);
 assert.equal(requests.length, 1);
 assert.equal(requests[0].path, '/api/operations/recovery-status.cgi');
 assert.deepEqual(requests[0].payload, {nonce});
 assert.equal(element('recovery-start').hidden, true);
 assert.equal(store.has(storageKey), false);
});

test('an unverified plan or declined confirmation sends no recovery request', async () => {
 const blocked = openRecoveryConsole({available: false});
 const declined = openRecoveryConsole({confirmation: false});
 await new Promise(setImmediate);
 assert.equal(blocked.element('recovery-start').hidden, true);
 assert.match(blocked.element('recovery-state').textContent, /Сохраните отчёт/);
 await declined.element('recovery-start').click();
 for (const run of [blocked, declined]) {
  assert.equal(run.requests.some(request => request.payload !== null), false);
  assert.equal(run.store.has(storageKey), false);
 }
});
