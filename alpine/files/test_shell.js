// Test the trusted shell with a simulated DOM, message port, and HTTP transport.
const {test}=require('node:test');
const assert=require('node:assert/strict');
const vm=require('node:vm'),fs=require('node:fs');
const html=fs.readFileSync(__dirname+'/shell.html','utf8');
const script=html.split('<script>')[1].split('</script>')[0];

function harness(){
 const ids=new Map(),calls=[],sent=[],inits=[],store=new Map(),uploads=[];
 class Element {
   constructor(){this.hidden=false;this.value='';this.handlers={};this.attrs={};this.contentWindow={postMessage:(message,origin,ports)=>inits.push({message,origin,ports})};}
   setAttribute(k,v){this.attrs[k]=v;}focus(){}addEventListener(n,f){this.handlers[n]=f;}remove(){this.removed=true;}
 }
 class MessageChannel {
   constructor(){this.port1={postMessage:m=>sent.push(m),close(){this.closed=true;},start(){}};this.port2={};}
 }
 class XHR {
   constructor(){this.upload={};this.status=200;this.responseText='';uploads.push(this);}
   open(method,path){this.path=path;}setRequestHeader(k,v){this[k]=v;}
   send(file){this.file=file;}abort(){this.aborted=true;if(this.onloadend)this.onloadend();}
 }
 const document={
  getElementById:id=>{if(!ids.has(id))ids.set(id,new Element());return ids.get(id);},createElement:()=>new Element(),body:{append(el){el.handlers.load();}}
 };
 const ctx=vm.createContext({document,location:{pathname:'/embedded',hash:''},history:{replaceState(){}},MessageChannel,Blob,URLSearchParams,XMLHttpRequest:XHR,AbortController,
  sessionStorage:{getItem:k=>store.get(k),setItem:(k,v)=>store.set(k,v),removeItem:k=>store.delete(k)},localStorage:{getItem:k=>store.get(k),setItem:(k,v)=>store.set(k,v)},
  setTimeout:()=>1,clearTimeout(){},console,fetch:async(path,options)=>{calls.push({path,options});return {status:200,ok:true,json:async()=>({ok:true}),text:async()=>''};}});
 vm.runInContext(script,ctx);
 const run=code=>vm.runInContext(code,ctx);
 run("activateSession('private-test-token', Date.now()+120000)");
 return {run,ids,calls,sent,inits,store,uploads};
}
test('sandboxed workspace receives only protocol and preferences; shell gates API calls',async()=>{
 const h=harness();
 assert.equal(h.inits.length,1);
 assert.equal(h.inits[0].origin,'*'); // opaque origin, directed at this frame
 assert.equal(h.run('frame.attrs.sandbox'),'allow-scripts allow-downloads allow-modals');
 assert.ok(!JSON.stringify(h.inits[0].message).includes('private-test-token'));
 await h.run("receive(port,{op:'api',id:1,path:'/api/list',body:{}})");
 assert.equal(h.calls.length,0); // unacknowledged frontend cannot act
 await h.run("receive(port,{op:'ready',version:1})");
 assert.equal(h.run('frame.hidden'),false);
 await h.run("receive(port,{op:'api',id:2,path:'/api/unlock',body:{password:'fake'}})");
 await h.run("receive(port,{op:'api',id:3,path:'https://evil.example',body:{}})");
 assert.equal(h.calls.length,0);
 assert.equal(h.sent.at(-1).status,400);
 await h.run("receive(port,{op:'api',id:4,path:'/api/list',body:{path:''}})");
 assert.equal(h.calls[0].path,'/api/list');
 assert.equal(h.calls[0].options.headers.Authorization,'Bearer private-test-token');
 assert.deepEqual(JSON.parse(JSON.stringify(h.sent.at(-1).value)),{ok:true});
 assert.ok(!JSON.stringify(h.sent).includes('private-test-token'));
 await h.run("receive(port,{op:'prefs',value:{view:'icons',pins:['docs','../etc','/etc','a/../b'],password:'fake'}})");
 assert.deepEqual(JSON.parse(h.store.get('valkyrie.files.layout')),{view:'icons',pins:['docs']});
 await h.run("receive(port,{op:'lock'})");
 assert.equal(h.run('token'),'');
 assert.equal(h.run('frame'),null);
 assert.equal(h.calls.at(-1).path,'/api/lock');
});
test('uploads use fixed endpoint, progress and cancellation through trusted shell',async()=>{
 const h=harness();
 await h.run("receive(port,{op:'ready',version:1})");
 await h.run("receive(port,{op:'upload',id:7,dir:'docs',name:'a.txt',file:new Blob(['abc']),replace:false})");
 assert.equal(h.uploads.length,1);
 const x=h.uploads[0];assert.equal(x.path,'/api/upload?dir=docs&name=a.txt&replace=0&mtime=');
 assert.equal(x.Authorization,'Bearer private-test-token');
 x.upload.onprogress({loaded:2,total:3});
 assert.equal(h.sent.at(-1).loaded,2);
 x.onloadend();
 assert.equal(h.sent.at(-1).status,200);
 await h.run("receive(port,{op:'upload',id:8,dir:'docs',name:'x',file:new Blob(['x']),replace:false})");
 await h.run("receive(port,{op:'cancel',id:8})");
 assert.equal(h.uploads[1].aborted,true);
});
test('a navigated frame is disconnected instead of receiving a fresh capability',async()=>{
 const h=harness();await h.run("receive(port,{op:'ready',version:1})");
 h.run('frame.handlers.load()');
 assert.equal(h.inits.length,1);assert.equal(h.run('port'),null);assert.equal(h.run('frame'),null);
 assert.equal(h.ids.get('retry').hidden,false);
});
