const {test}=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const path=require('node:path');
const scripts=path.resolve(__dirname,'../../webui/static/assets/js');
const flush=()=>new Promise(resolve=>setImmediate(resolve));
function harness(fetch) {
  const elements=new Map(), timers=new Map(), redirects=[],toasts=[];
  let seq=0,bindingCount=0;
  function element(id='') {
    if(elements.has(id))return elements.get(id);
    const handlers={};
    const el={id,hidden:true,disabled:false,value:'',type:'password',textContent:'',dataset:{},childNodes:[],children:[],
      classList:{add(){},remove(){},toggle(){},contains(){return false;}},
      addEventListener(name,fn){bindingCount++;handlers[name]=fn;},dispatch(name){return handlers[name]?.({preventDefault(){},currentTarget:el});},
      querySelector(){return null;},querySelectorAll(){return [];},getAttribute(){return null;},setAttribute(){},removeAttribute(){},
      replaceChildren(...children){el.children=children;},
      appendChild(child){el.children.push(child);},append(child){el.children.push(child);},focus(){},remove(){}};
    if(id)elements.set(id,el);return el;
  }
  const document={getElementById:element,querySelectorAll(){return[];},querySelector(){return null;},createElement(){return element();},addEventListener(){},body:element('body')};
  const window={document,location:{replace(url){redirects.push(url);},origin:'http://localhost'},
    setTimeout(fn,ms){timers.set(++seq,{fn,ms});return seq;},clearTimeout(id){timers.delete(id);},setInterval(){},addEventListener(){}};
  const ctx=vm.createContext({window,document,fetch,AbortController,setTimeout:window.setTimeout,clearTimeout:window.clearTimeout,console,Map,URLSearchParams});
  function load(file){vm.runInContext(fs.readFileSync(path.join(scripts,file),'utf8'),ctx,{filename:file});ctx.BROrayUI=window.BROrayUI;}
  element('page-loader').hidden=false; // matches the actual protected page HTML
  load('common.js');
  return {window,document,element,load,timers,redirects,toasts,ctx,get bindingCount(){return bindingCount;}};
}
for(const phase of ['headers','body'])test(`login recovers from hanging ${phase} without replay`,async()=>{
  let logins=0,signal;
  const h=harness(async(url,opts)=>{
    if(url.endsWith('session.cgi'))return{ok:false,status:401,json:async()=>({error:'SESSION_REQUIRED'})};
    logins++;signal=opts.signal;
    const stalled=()=>new Promise((resolve,reject)=>signal?.addEventListener('abort',()=>reject(new DOMException('aborted','AbortError')),{once:true}));
    return phase==='headers'?stalled():{ok:true,status:200,json:stalled};
  });
  h.load('login.js');await flush();
  h.element('login').value='synthetic';h.element('password').value='synthetic';
  const action=h.element('login-form').dispatch('submit');await flush();
  assert.equal(h.element('login-submit').disabled,true);
  assert.ok(h.timers.size>0,'login has no bounded deadline');
  for(const t of [...h.timers.values()])t.fn();
  await action;
  assert.equal(signal.aborted,true);
  assert.equal(h.element('login-submit').disabled,false);
  assert.equal(h.element('password').value,'');
  assert.equal(h.element('login-error').hidden,false);
  assert.equal(h.element('login-error').dataset.errorCode,'REQUEST_TIMEOUT');
  assert.equal(logins,1);assert.deepEqual(h.redirects,[]);
  assert.equal(h.timers.size,0);
});
const authReply=(status,body)=>({ok:status>=200&&status<300,status,json:async()=>body});

for(const [address, upgrade] of [
  ['http://router.keenetic.link/', 'https://router.keenetic.link/'],
  ['https://router.keenetic.link/', null],
  ['http://192.168.1.1:8080/', null],
  ['http://router.keenetic.link:8080/', null],
  ['http://router.keenetic.link.test/', null],
])test(`login uses HTTPS only for standard HTTP KeenDNS access at ${address}`,async()=>{
  const calls=[];
  const h=harness(async(url,options)=>{
    calls.push({url,method:options.method});
    return authReply(401,{ok:false,error:'SESSION_REQUIRED'});
  });
  const {protocol,hostname,port,origin}=new URL(address);
  Object.assign(h.window.location,{protocol,hostname,port,origin});
  h.load('login.js');
  await flush();
  assert.deepEqual(h.redirects,upgrade?[upgrade]:[]);
  assert.deepEqual(calls,upgrade?[]:[{url:'/api/session.cgi',method:'GET'}]);
});

test('login shows an explicit denial returned in an HTTP 200 envelope',async()=>{
  const h=harness(async(url)=>url.endsWith('session.cgi')
    ?authReply(401,{ok:false,error:'SESSION_REQUIRED'})
    :authReply(200,{ok:false,error:'INVALID_CREDENTIALS',message:'Неверный логин или пароль.'}));
  h.load('login.js');await flush();
  h.element('login').value='fixture';h.element('password').value='fixture';
  await h.element('login-form').dispatch('submit');
  assert.deepEqual(h.redirects,[]);
  assert.equal(h.element('login-error').hidden,false);
  assert.equal(h.element('login-error').textContent,'Неверный логин или пароль.');
  assert.equal(h.element('login-error').dataset.errorCode,'INVALID_CREDENTIALS');
  assert.equal(h.element('password').value,'');
});

for(const cookie of ['missing','present'])test(`login verifies the new session when cookie is ${cookie}`,async()=>{
  let submitted=false,postCount=0,afterLoginChecks=0;
  const h=harness(async(url)=>{
    if(url.endsWith('login.cgi')){
      ++postCount;submitted=true;
      return authReply(200,{ok:true,user:'fixture',redirect:'/home.html'});
    }
    if(submitted)++afterLoginChecks;
    return submitted&&cookie==='present'
      ?authReply(200,{ok:true,authenticated:true,user:'fixture'})
      :authReply(401,{ok:false,error:'SESSION_REQUIRED'});
  });
  h.load('login.js');await flush();
  h.element('login').value='fixture';h.element('password').value='fixture';
  await h.element('login-form').dispatch('submit');
  assert.equal(postCount,1);
  assert.equal(afterLoginChecks,1);
  assert.equal(h.element('login-submit').disabled,false);
  assert.equal(h.element('login-error').hidden,cookie==='present');
  assert.deepEqual(h.redirects,cookie==='present'?['/home.html']:[]);
  if(cookie==='missing'){
    assert.equal(h.element('login-error').dataset.errorCode,'LOGIN_SESSION_UNCONFIRMED');
    assert.match(h.element('login-error').textContent,/сесси/iu);
  }
});

test('anonymous HTTP 200 envelope does not redirect the login form',async()=>{
  const h=harness(async()=>authReply(200,{ok:false,error:'SESSION_REQUIRED'}));
  h.load('login.js');await flush();
  assert.deepEqual(h.redirects,[]);
});
test('late initial session cannot replace an explicit login refusal',async()=>{
  let releaseInitial;
  const initial=new Promise(resolve=>{releaseInitial=resolve;});
  const h=harness(async(url)=>url.endsWith('session.cgi') ? initial
    : authReply(401,{ok:false,error:'INVALID_CREDENTIALS',message:'Неверный логин или пароль.'}));
  h.load('login.js');await flush();
  h.element('login').value='fixture';h.element('password').value='fixture';
  await h.element('login-form').dispatch('submit');
  assert.equal(h.element('login-error').dataset.errorCode,'INVALID_CREDENTIALS');
  assert.equal(h.element('login-submit').disabled,false);
  releaseInitial(authReply(200,{ok:true,authenticated:true,user:'prior-session'}));
  await flush();
  assert.deepEqual(h.redirects,[]);
  assert.equal(h.element('login-error').hidden,false);
});
test('slow non-auth operations retain their existing duration contract',async()=>{
  const h=harness(async()=>{
    assert.equal(h.timers.size,0,'non-auth operation received the authentication deadline');
    return {ok:true,status:200,json:async()=>({success:true})};
  });
  await h.window.BROrayUI.apiRequest('/api/routes/export.cgi',{method:'POST',body:{}});
  assert.equal(h.timers.size,0);
});
test('Xray initial session transport failure is not a logout and offers retry',async()=>{
  const h=harness(async()=>{throw new Error('temporary cloud failure');});
  h.window.BROrayUI.toast=(...x)=>h.toasts.push(x);
  h.load('xray.js');await flush();
  assert.deepEqual(h.redirects,[],'network error redirected a valid session to login');
  assert.equal(h.element('page-loader').hidden,false);
  assert.ok(h.element('page-loader').children.some(x=>x.textContent==='Повторить'),'missing recovery action');
});
test('Xray initial expired session still redirects to login',async()=>{
  const h=harness(async()=>({ok:false,status:401,json:async()=>({error:'SESSION_REQUIRED'})}));
  h.load('xray.js');await flush();
  assert.ok(h.redirects.length>0);
});
test('Keenetic initial session transport failure is not a logout and offers retry',async()=>{
  const h=harness(async()=>{throw new Error('temporary cloud failure');});
  h.window.BROrayUI.toast=(...x)=>h.toasts.push(x);
  h.load('keenetic.js');await flush();
  assert.deepEqual(h.redirects,[],'network error redirected a valid session to login');
  assert.equal(h.element('page-loader').hidden,false);
  assert.ok(h.element('page-loader').children.some(x=>x.textContent==='Повторить'),'missing recovery action');
});
test('BROray page authentication has a deadline too',async()=>{
  const h=harness(async(url,opts)=>new Promise((resolve,reject)=>opts.signal?.addEventListener('abort',()=>reject(new DOMException('aborted','AbortError')),{once:true})));
  h.load('broray.js');await flush();
  assert.ok(h.timers.size>0,'BROray page session fetch has no bounded deadline');
  for(const timer of [...h.timers.values()])timer.fn();
  await flush();
  assert.deepEqual(h.redirects,[]);
});

test('cleanup uses the matching label for a preview, measured delta, and size-only result',async()=>{
  const mb=1024*1024, requests=[], confirmations=[];
  let result;
  const h=harness(async(url,options)=>{
    assert.equal(url,'/api/broray/cleanup.cgi');
    assert.equal(options.method,'POST');
    requests.push(JSON.parse(options.body));
    return {ok:true,status:200,text:async()=>JSON.stringify({success:true,data:result})};
  });
  h.document.readyState='loading';
  h.window.BROrayDialogs={async confirm(options){confirmations.push(options.message);return true;}};
  h.window.BROrayUI.toast=(...args)=>h.toasts.push(args);
  const source=fs.readFileSync(path.join(scripts,'broray.js'),'utf8');
  vm.runInContext(source.replace(/\}\)\(\);\s*$/,'window.cleanupFixture={renderCleanupPlan,runCleanup};})();'),h.ctx);
  const flow=h.window.cleanupFixture;
  const html=fs.readFileSync(path.join(scripts,'../../broray.html'),'utf8');
  assert.match(html,/<dt id="cleanup-bytes-label">Размер выбранных данных<\/dt>/);
  const scenarios=[
    [6*mb,'Изменение свободного места','6 МБ'],
    [0,'Изменение свободного места','0 Б'],
    [-mb,'Изменение свободного места','−1 МБ'],
    [undefined,'Изменение свободного места','Замер недоступен'],
  ];
  for(const [availableChangeBytes,label,value] of scenarios){
    result={deletedCount:1,freedBytes:15*mb,availableChangeBytes};
    flow.renderCleanupPlan({token:'fixture-token',estimatedBytes:15*mb,candidateCount:1,candidates:[]});
    assert.equal(h.element('cleanup-bytes').textContent,'Оценка недоступна');
    flow.renderCleanupPlan({token:'fixture-token',estimatedBytes:15*mb,estimatedAvailableBytes:2*mb,candidateCount:1,candidates:[]});
    assert.equal(h.element('cleanup-bytes-label').textContent,'Ожидаемое освобождение места');
    assert.equal(h.element('cleanup-bytes').textContent,'≈ 2 МБ');
    await flow.runCleanup({currentTarget:h.element('cleanup-run')});
    assert.match(confirmations.at(-1),/Ожидаемое освобождение места — ≈ 2 МБ/);
    assert.match(confirmations.at(-1),/Размер выбранных данных — 15 МБ/);
    assert.equal(h.element('cleanup-bytes-label').textContent,label);
    assert.equal(h.element('cleanup-bytes').textContent,value);
  }
  assert.deepEqual(requests,scenarios.map(()=>({token:'fixture-token'})));
});

test('Subscriptions initial transport failure preserves session and offers retry',async()=>{
  const h=harness(async()=>{throw new Error('temporary cloud failure');});
  h.load('subscriptions.js');await flush();
  assert.deepEqual(h.redirects,[],'subscriptions transport error redirected to login');
  assert.equal(h.element('page-loader').hidden,false);
  assert.ok(h.element('page-loader').children.some(x=>x.textContent==='Повторить'),'missing recovery action');
});

test('Subscriptions expired session still redirects to login',async()=>{
  const h=harness(async()=>({ok:false,status:401,json:async()=>({error:'SESSION_REQUIRED'})}));
  h.load('subscriptions.js');await flush();
  assert.ok(h.redirects.length>0);
});

for(const page of ['xray','keenetic','subscriptions','servers','broray']){
  for(const failure of ['network','503'])test(`${page} initial ${failure} can retry without duplicate actions`,async()=>{
    const calls=[];
    const h=harness(async(url,opts)=>{
      calls.push({url,method:opts.method||'GET'});
      if(failure==='network')throw new Error('temporary transport failure');
      return {ok:false,status:503,json:async()=>({error:'TEMPORARY_UNAVAILABLE'})};
    });
    h.window.BROrayUI.toast=()=>{};
    h.load(page+'.js');await flush();
    assert.deepEqual(h.redirects,[]);
    assert.equal(h.element('app').hidden,true,'failed initial auth exposed app controls');
    assert.equal(h.element('page-loader').hidden,false,'missing persistent connection failure');
    const retry=h.element('page-loader').children.find(x=>x.textContent==='Повторить');
    assert.ok(retry,'missing explicit retry action');
    const before=h.bindingCount;
    retry.dispatch('click');await flush();
    assert.equal(h.bindingCount,before+1,'page action handlers were rebound during retry');
    assert.equal(calls.length,2,'retry duplicated request or started unrequested work');
    assert.ok(calls.every(x=>x.url==='/api/session.cgi'&&x.method==='GET'));
    assert.deepEqual(h.redirects,[]);
  });
}
