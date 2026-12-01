const {test}=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs'),path=require('node:path'),vm=require('node:vm');
async function render(data) {
 const nodes=new Map();
 function make(id=''){return {id,content:'',children:[],dataset:{},hidden:false,
  get textContent(){return this.content+this.children.map(c=>c.textContent||'').join(' ');},
  set textContent(value){this.content=String(value);this.children=[];},
  append(...children){this.children.push(...children);},appendChild(child){this.children.push(child);},
  replaceChildren(...children){this.content='';this.children=children;},
  addEventListener(){},setAttribute(){},querySelectorAll(){return []},focus(){}};}
 const node=id=>{if(!nodes.has(id))nodes.set(id,make(id));return nodes.get(id)};
 const document={readyState:'complete',hidden:true,activeElement:null,getElementById:node,createElement(){return make()},addEventListener(){}};
 const fetch=async url=>({ok:true,json:async()=>url.includes('events')?{events:[]}:data});
 vm.runInNewContext(fs.readFileSync(path.join(__dirname,'../../webui/static/assets/js/background-operations.js'),'utf8'),{document,window:{location:{origin:'http://fixture.invalid'}},fetch,AbortController,setTimeout(){return 1},clearTimeout(){},Date,Map,Set,Array,JSON});
 for(let i=0;i<8;i++)await new Promise(r=>setImmediate(r));
 return node;
}

test('active waiting operation renders the queue recovery reason',async()=>{
 const node=await render({complete:true,automationPaused:false,globalFence:'managed_stale',
  operations:[{operationId:'op-queue-one',requestId:'q-one',running:true,type:'server_operation',source:'USER',phase:'waiting',cancelability:'protected',ownerStatus:'ACTIVE'}],
  queue:[{operationId:'op-queue-one',requestId:'q-one',state:'running',type:'server_operation',source:'USER',reason:'reserve_recovery_required',message:'Изменения ожидают восстановления незавершённой операции. Откройте резервирование или диагностику.'}]});
 assert.match(node('bg-list').textContent,/ожидают восстановления незавершённой операции/);
});


test('r17 unknown receipt history explains uncertain outcome',async()=>{
 const node=await render({complete:true,automationPaused:false,operations:[],queue:[{requestId:'q-old',state:'failed',source:'USER',type:'server_operation',reason:'request_outcome_unconfirmed',message:'Сохраните диагностику; запрос не повторялся.'}]});
 assert.match(node('bg-history-list').textContent,/Результат не подтверждён/);
 assert.match(node('bg-history-list').textContent,/Сохраните диагностику/);
});

test('r17 missing durable proof is explicit on operations page',async()=>{
 const node=await render({complete:false,automationPaused:false,errors:['RESERVE_RECEIPTS_UNCONFIRMED'],operations:[],queue:[]});
 assert.match(node('bg-summary').textContent,/Квитанции предыдущих запросов не подтверждены/);
 assert.match(node('bg-summary').textContent,/диагностик/);
});
