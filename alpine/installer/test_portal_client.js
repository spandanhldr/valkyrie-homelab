/* Test the port-bound browser handoff and shim without a real ttyd or browser. */
const {test}=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const path=require('node:path');
const read=name=>fs.readFileSync(path.join(__dirname,name),'utf8');
const extract=name=>read(name).split('<script>')[1].split('</script>')[0];
const fakeProof='P'.repeat(43), ticket='T'.repeat(43);

test('bridge ignores wrong ports and unrelated windows, transfers only a one-use ticket',async()=>{
 const parent={messages:[],postMessage(data,origin){this.messages.push([data,origin]);}};
 let receive,requests=[];
 const window={addEventListener(type,fn){assert.equal(type,'message');receive=fn;}};
 const context={window,parent,localStorage:{getItem:()=>fakeProof},fetch:async(url,options)=>{
   requests.push({url,options});return {ok:true,json:async()=>({ticket})};
 }};
 vm.runInNewContext(extract('portal-bridge.html'),context);
 await receive({origin:'https://valkyrie.local:9443',source:parent,data:'valkyrie-terminal-request'});
 await receive({origin:'https://valkyrie.local:9445',source:{},data:'valkyrie-terminal-request'});
 assert.equal(requests.length,0);
 await receive({origin:'https://valkyrie.local:9445',source:parent,data:'valkyrie-terminal-request'});
 assert.equal(requests.length,1);
 assert.equal(requests[0].url,'/__valkyrie/terminal-ticket');
 assert.equal(requests[0].options.headers['X-Valkyrie-Proof'],fakeProof);
 assert.equal(parent.messages.length,1);
 assert.equal(parent.messages[0][0].ticket,ticket);
 assert.equal(parent.messages[0][1],'https://valkyrie.local:9445');
 assert.ok(!JSON.stringify(parent.messages).includes(fakeProof));
 await receive({origin:'https://valkyrie.local:9445',source:parent,data:'valkyrie-terminal-request'});
 assert.equal(requests.length,1);
});
test('ttyd shim attaches terminal proof only to the same-origin private token and websocket paths',async()=>{
 class NativeWS{constructor(url,protocols){this.url=url;this.protocols=protocols;}}
 class XHR{open(method,url){this.url=url;}setRequestHeader(k,v){this.header=[k,v];}send(){}}
 const calls=[];
 const window={WebSocket:NativeWS,fetch:(url,options)=>{calls.push([url,options]);return Promise.resolve({});}};
 const context={window,sessionStorage:{getItem:()=>fakeProof},location:{href:'https://valkyrie.local:9445/',host:'valkyrie.local:9445'},URL,Headers,Request,XMLHttpRequest:XHR};
 vm.runInNewContext(read('portal-terminal-shim.js'),context);
 const ws=new window.WebSocket('wss://valkyrie.local:9445/ws',['tty']);
 assert.equal(ws.url,'wss://valkyrie.local:9445/__valkyrie/ws');
 assert.equal(ws.protocols.join(','),'tty,valkyrie.'+fakeProof);
 const external=new window.WebSocket('wss://valkyrie.local:9443/ws',['tty']);
 assert.equal(external.protocols.join(','),'tty');
 await window.fetch('https://valkyrie.local:9445/token');
 assert.equal(calls[0][0],'/__valkyrie/token');
 assert.equal(calls[0][1].headers.get('X-Valkyrie-Proof'),fakeProof);
 await window.fetch('https://valkyrie.local:9443/token');
 assert.equal(calls[1][1],undefined);
 const xhr=new XHR();xhr.open('GET','/token');xhr.send();
 assert.equal(xhr.url,'/__valkyrie/token');assert.equal(xhr.header[1],fakeProof);
});
