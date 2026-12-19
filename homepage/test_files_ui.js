// Simulated DOM and dashboard: tests the file manager page without a server.
const {test}=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs'), vm=require('node:vm');
const html=fs.readFileSync(__dirname+'/pages/files.html','utf8');
const script=html.split('<script>')[1].split('</script>')[0];

class Element {
  constructor(tag='div'){
    this.tagName=tag.toUpperCase();this.children=[];this.dataset={};this.style={};this.attributes={};this.className='';
    this.hidden=false;this.disabled=false;this.value='';this.checked=false;
    this.classList={toggle:(name,on)=>{let set=new Set(this.className.split(' ').filter(Boolean));if(on===undefined)on=!set.has(name);if(on)set.add(name);else set.delete(name);this.className=[...set].join(' ');},contains:name=>this.className.split(' ').includes(name),add:name=>this.classList.toggle(name,true),remove:name=>this.classList.toggle(name,false)};
  }
  append(...nodes){this.children.push(...nodes);}
  prepend(...nodes){this.children.unshift(...nodes);}
  replaceChildren(...nodes){this.children=nodes;}
  get firstChild(){return this.children[0];}
  setAttribute(k,v){this.attributes[k]=v;}
  querySelector(sel){return this.children.find(e=>e instanceof Element&&e.tagName===sel.toUpperCase())||this.children.map(e=>e instanceof Element&&e.querySelector(sel)).find(Boolean)||null;}
  addEventListener(){}
  focus(){}
  select(){}
}
function harness(){
  const ids=Object.fromEntries([...html.matchAll(/\bid="([^"]+)"/g)].map(m=>[m[1],new Element()]));
  const sort=['name','size','mtime'].map(key=>{const e=new Element('button');e.dataset.sort=key;e.append(new Element('span'));return e;});
  const modes=['viewIcons','viewDetails','viewCompact'];modes.forEach((id,i)=>ids[id].dataset.view=['icons','details','compact'][i]);
  const storage=new Map();
  const document={getElementById:id=>ids[id],createElement:tag=>new Element(tag),addEventListener(){},querySelectorAll(sel){if(sel==='[data-sort]')return sort;if(sel==='button[data-view]')return modes.map(id=>ids[id]);if(sel==='.item')return ids.rows.children.filter(e=>e.classList.contains('item'));return [];}};
  const folders={'':[entry('alpine','dir'),entry('archive','dir'),entry('.hidden'),entry('readme.txt')],alpine:[entry('a.txt'),entry('b.txt')],archive:[]};
  const calls=[];
  const store=()=>{const m=new Map();return {getItem:k=>m.has(k)?m.get(k):null,setItem:(k,v)=>m.set(k,String(v)),map:m};};
  const local=store(),session=store();
  const parent={location:{hash:'#files',replace(){}},history:{replaceState(a,b,url){parent.location.hash=url;}},
    async authFetch(path,options){
      const op=path.replace('api/v1/files/',''),body=JSON.parse(options.body);calls.push(['/api/'+op,body]);
      let status=200,value={ok:true};
      if(op==='list'){const entries=folders[body.path];if(!entries){status=400;value={error:'Not found'};}
        else value={path:body.path,entries,home:'/home/bubun',storage:{free:1000,total:2000,fstype:'tmpfs',ram:true},writable:true};}
      return {status,ok:status===200,json:async()=>value};
    }};
  const window={innerWidth:1400,parent,addEventListener(){}};
  const ctx=vm.createContext({document,window,innerWidth:1400,localStorage:local,sessionStorage:session,location:{hash:''},setTimeout:()=>0,clearTimeout(){},console,URLSearchParams});
  vm.runInContext(script,ctx);
  const run=code=>vm.runInContext(code,ctx);
  assert.equal(run('connected'),true);
  return {run,ids,calls,storage:local.map,parent};
}
function entry(name,type='file'){return {name,type,size:100,mtime:0,mode:'-rw-------',link:false};}
test('navigation history, address parsing, view preferences, pins',async()=>{
  const {run,ids,storage}=harness();
  await run("open_('')");
  assert.equal(ids.table.dataset.view,'icons');
  assert.equal(ids.rows.children.length,3);
  await run("open_('alpine')");
  await run("open_('archive')");
  await run("open_('alpine','history',1)");
  assert.equal(run('cwd'),'alpine');assert.equal(ids.forward.disabled,false);
  await run('refresh()');assert.equal(run('trail.length'),3);
  await run("open_('missing')");assert.equal(run('cwd'),'alpine');
  assert.equal(run("parseAddress('/home/bubun/archive','/home/bubun')"),'archive');
  assert.throws(()=>run("parseAddress('/etc','/home/bubun')"),/home directory/);
  ids.pinFolder.onclick();assert.deepEqual(JSON.parse(storage.get('valkyrie.files.prefs.v1')).pins,['alpine']);
  ids.viewDetails.onclick();assert.equal(ids.table.dataset.view,'details');
  ids.viewCompact.onclick();assert.equal(ids.table.dataset.view,'compact');
});
test('selection, filtering, copy and cut paste destinations',async()=>{
  const {run,ids,calls}=harness();
  await run("open_('alpine')");
  run("sel.add('a.txt');syncSel();capture('copy')");
  assert.equal(ids.pasteSel.disabled,true);
  await run("open_('archive')");
  assert.equal(ids.pasteSel.disabled,false);
  await run('paste()');
  assert.deepEqual(calls.find(c=>c[0]==='/api/copy')[1],{path:'alpine',names:['a.txt'],dest:'archive'});
  await run("open_('alpine')");
  run("sel.add('b.txt');syncSel();capture('move')");
  await run("open_('archive')");await run('paste()');
  assert.deepEqual(calls.find(c=>c[0]==='/api/move')[1],{path:'alpine',names:['b.txt'],dest:'archive'});
  assert.equal(run('clipboard'),null);
  await run("open_('alpine')");
  run("sel.add('a.txt');syncSel()");
  ids.filter.value='b.txt';ids.filter.oninput();
  assert.equal(run('sel.size'),0);assert.equal(ids.delSel.disabled,true);
});

test('embedded workspace has no outer border or rounded corners',()=>{
  assert.match(html,/\.embedded #app\{[^}]*border:0;border-radius:0\}/);
});

test('page uses the dashboard session and the Backend API only',()=>{
  for(const old of ['valkyrie-files-init','postMessage','/api/unlock','id="password"','Authorization','/dl?','lockBtn',':9447'])assert.ok(!html.includes(old),old);
  assert.ok(html.includes("host.authFetch('api/v1/files/'"));
  assert.ok(html.includes("/__valkyrie/api/v1/files/upload?"));
  assert.ok(html.includes("/__valkyrie/api/v1/files/download?ticket="));
});

test('folder in the dashboard address survives reloads',async()=>{
  const {run,parent}=harness();
  await run("open_('alpine')");
  assert.equal(parent.location.hash,'#files/alpine');
});
