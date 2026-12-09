import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import vm from "node:vm";

const asset = new URL("./static/assets/js/routes-operation.js", import.meta.url);
const code = fs.readFileSync(asset, "utf8");
const flush = () => new Promise(resolve => setImmediate(resolve));

test("an unanswered native progress GET must not permanently stop automatic polling",async () => {
    let calls=0,id=0;
    const timers=new Map();
    const events=[];
    const document={
        readyState:"complete",hidden:false,getElementById(){return null;},
        dispatchEvent(event){events.push(event.type);}
    };
    const window={
        AbortController,
        setTimeout(fn,delay){timers.set(++id,{fn,delay});return id;},
        clearTimeout(n){timers.delete(n);},
        BROrayUI:{
            apiRequest(url,{method,signal}) {
                assert.equal(url,"/api/routes/operation-status.cgi");
                assert.equal(method,"GET");
                calls++;
                if(calls===1) return Promise.resolve({active:true,running:true,bundleId:"fixture"});
                if(calls===2) return new Promise((_,reject)=>signal.addEventListener("abort",()=>reject(signal.reason),{once:true}));
                return Promise.resolve({active:false});
            }
        }
    };
    vm.runInNewContext(code,{document,window,AbortController,CustomEvent:class {
        constructor(type,options){this.type=type;this.detail=options.detail;}
    }});
    await flush();
    assert.equal(window.BROrayRoutesOperationUI.getCurrent().running,true);
    const firstPoll=[...timers].find(([,v])=>v.delay===1000);
    assert(firstPoll,"initial polling interval absent");
    timers.delete(firstPoll[0]);
    firstPoll[1].fn();
    await flush();
    assert.equal(calls,2);
    const deadline=[...timers].find(([,value])=>value.delay>0);
    assert(deadline,"no deadline or further polling timer remains after a stalled GET");
    timers.delete(deadline[0]);
    deadline[1].fn();
    await flush();
    const retry=[...timers].find(([,value])=>value.delay===1000);
    assert(retry,"polling did not resume after deadline");
    timers.delete(retry[0]);
    retry[1].fn();
    await flush();
    assert.equal(window.BROrayRoutesOperationUI.getCurrent().active,false);
    assert(events.includes("broray:routes-operation-finished"));
});
