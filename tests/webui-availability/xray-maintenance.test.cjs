const {test}=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs'),path=require('node:path'),vm=require('node:vm');
const tick=()=>new Promise(r=>setImmediate(r));
function harness(accept=true,diagnostics){
 const nodes=new Map(),calls=[],dialogs=[];
 function element(){const listeners={};const children=[];return {listeners,children,childNodes:children,dataset:{},disabled:false,checked:false,hidden:false,textContent:'',value:'',classList:{add(){},remove(){},toggle(){},contains(){return false}},querySelector(){return null},setAttribute(){},removeAttribute(){},getAttribute(){return null},appendChild(c){children.push(c)},addEventListener(k,f){listeners[k]=f},remove(){}};}
 const document={getElementById(id){if(!nodes.has(id))nodes.set(id,element());return nodes.get(id)},createElement:element};
 const window={setInterval(){},setTimeout(){return 1},clearTimeout(){},BROrayUI:{apiRequest:async(url,opt)=>{calls.push({url,body:opt.body});if(url.endsWith('/diagnostics.cgi'))return {data:diagnostics};if(url.includes('operation-status'))return {data:{operationRunning:false}};if(url.includes('status.cgi'))return {data:{installed:true,version:'26.11.9',configExists:true,configValid:true}};return {success:true,data:{accepted:true,operationId:'fixture-op'}}},toast(){}},BROrayDialogs:{confirm:async d=>{dialogs.push(d);return accept}}};
 let source=fs.readFileSync(path.join(__dirname,'../../webui/static/assets/js/xray.js'),'utf8');
 source=source.replace('    bindEvents();\n    initialize();',`    bindEvents(); window.fixture={renderStatus,installRelease,applyControlState,spaceReady,storagePlan,renderStoragePlan,releaseWarnings,setState:function(s,u,rows){latestStatus=s;Object.assign(latestUpdate,u);releaseCatalog=rows;catalogCurrentVersion=s.version||"";selectedTag=rows[0].tagName;}};`);
 vm.runInNewContext(source,{window,document,setTimeout(){return 1},clearTimeout(){},console});
 const row={tagName:'v26.11.9',version:'26.11.9',available:true,installed:true,archiveSha256:'a'.repeat(64),prerelease:false,asset:{size:10},compatibility:{status:'compatible'}};
 window.fixture.setState({installed:true,version:'26.11.9',configExists:true,configValid:true},{checked:true,storageOk:true,reinstallAllowed:true,ramVerified:true,freeBytes:1e9,requiredBytes:1,lowSpaceAllowed:true,lowSpaceRequiredBytes:1,optFreeBytes:1e9,optRequiredBytes:1},[row]);
 return {api:window.fixture,row,nodes,calls,dialogs,document};
}
test('R11 confirmation keeps rollback on disk',async()=>{
 const h=harness(false);
 h.api.installRelease(h.row,h.document.getElementById('xray-update-install'));await tick();
 assert.equal(h.dialogs.length,1);assert.match(h.dialogs[0].message,/отката останется на накопителе/);assert.match(h.dialogs[0].message,/RAM/);assert.equal(h.calls.length,0);
});
test('R11 automatic request is sent once without a storage override',async()=>{
 const h=harness();
 h.api.installRelease(h.row,h.document.getElementById('xray-update-install'));await tick();
 const sent=h.calls.filter(x=>x.url.endsWith('/install.cgi'));assert.equal(sent.length,1);assert.equal(sent[0].body.allowLowSpace,undefined);
});
test('core removal has its own confirmation and preserves-data explanation',async()=>{
 const h=harness(false);const button=h.document.getElementById('xray-uninstall');
 assert.equal(typeof button.listeners.click,'function');button.listeners.click({currentTarget:button});await tick();
 assert.equal(h.dialogs.length,1);assert.match(h.dialogs[0].message,/сохран/);assert.equal(h.calls.length,0);
});
test('space budget follows selected release instead of an oversized latest release',()=>{
 const h=harness();h.row.asset.size=10*1048576;
 h.api.setState({installed:true,version:'26.11.9',binarySizeBytes:40*1048576},{checked:true,storageOk:false,reinstallAllowed:false,ramVerified:true,freeBytes:80*1048576,requiredBytes:120*1048576,optFreeBytes:48*1048576,optRequiredBytes:100*1048576},[h.row]);
 assert.equal(h.api.spaceReady(h.row),true);
});
test('unverified RAM is not reported as measured space shortage',()=>{
 const h=harness();h.api.setState({installed:true,version:'26.11.9'},{checked:true,ramVerified:false},[h.row]);
 assert.match(h.api.releaseWarnings(h.row),/подтвердить/);assert.doesNotMatch(h.api.releaseWarnings(h.row),/Недостаточно/);
 h.api.setState({installed:true,version:'26.11.9'},{checked:true,ramVerified:true,freeBytes:0,optFreeBytes:0},[h.row]);assert.match(h.api.releaseWarnings(h.row),/Недостаточно/);
});

test('running maintenance is not described as interrupted and completion restores controls',()=>{
 const h=harness();
 for(const state of ['installing','removing']){
  h.api.renderStatus({installed:true,version:'26.11.9',configExists:true,configValid:true,running:true,maintenanceStatus:state});
  const note=h.document.getElementById('xray-maintenance-note');
  assert.equal(note.hidden,false);assert.doesNotMatch(note.textContent,/прерван|утрат/);assert.match(note.textContent,/Выполняется/);
  assert.equal(h.document.getElementById('xray-uninstall').disabled,true);
 }
 h.api.renderStatus({installed:true,version:'26.11.9',configExists:true,configValid:true,running:true,maintenanceStatus:'ready'});
 assert.equal(h.document.getElementById('xray-maintenance-note').hidden,true);
 assert.equal(h.document.getElementById('xray-uninstall').disabled,false);
 h.api.renderStatus({installed:false,maintenanceStatus:'interrupted'});
 assert.match(h.document.getElementById('xray-maintenance-note').textContent,/прерван/);
});

test('Xray diagnostics omits the device trial from the cards and totals', async () => {
 const h = harness(true, {
  checks: [
   {id: 'socks-active', status: 'ok', title: 'SOCKS'},
   {id: 'real-device-test', status: 'warning', title: 'Испытание на Keenetic'},
   {id: 'opt-storage', status: 'warning', title: 'Свободное место /opt'},
   {id: 'config-valid', status: 'error', title: 'Проверка конфигурации'}
  ],
  summary: {ok: 1, warning: 2, error: 1}
 });
 await h.document.getElementById('xray-diagnostics').listeners.click();
 const cards = h.document.getElementById('diagnostics-list').children;
 assert.deepEqual(cards.map(card => card.children[1].children[0].textContent),
  ['SOCKS', 'Свободное место /opt', 'Проверка конфигурации']);
 assert.equal(h.document.getElementById('diagnostics-summary').textContent,
  'Успешно: 1 · Предупреждения: 1 · Ошибки: 1');
});

test('R11 automatic preparation, refusal and ordinary disk plan',()=>{
 const h=harness(),mb=1048576;
 const state={installed:true,version:h.row.version,binarySizeBytes:40*mb};
 h.row.asset.size=10*mb;
 h.api.setState(state,{freeBytes:100*mb,optFreeBytes:25*mb},[h.row]);
 assert.equal(h.api.storagePlan(h.row),'ram-staging');
 h.api.renderStoragePlan();
 assert.match(h.document.getElementById('xray-storage-plan').textContent,/Сжатая копия/);
 h.api.setState(state,{freeBytes:65*mb},[h.row]);
 assert.equal(h.api.spaceReady(h.row),false);
 h.api.renderStoragePlan();
 assert.match(h.document.getElementById('update-message').textContent,/Безопасную очистку/);
 h.api.setState(state,{optFreeBytes:60*mb},[h.row]);
 assert.equal(h.api.storagePlan(h.row),'normal');
 assert.equal(h.nodes.has('xray-low-space'),false);
});
