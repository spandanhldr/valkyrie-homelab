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
  showModal(){this.open=true;}
  close(){this.open=false;if(this.onclose)this.onclose();}
  select(){}
}
function harness(opts={}){
  const ids=Object.fromEntries([...html.matchAll(/\bid="([^"]+)"/g)].map(m=>[m[1],new Element()]));
  const sort=['name','size','mtime'].map(key=>{const e=new Element('button');e.dataset.sort=key;e.append(new Element('span'));return e;});
  const modes=['viewIcons','viewDetails','viewCompact'];modes.forEach((id,i)=>ids[id].dataset.view=['icons','details','compact'][i]);
  const storage=new Map();
  const document={body:new Element('body'),getElementById:id=>ids[id],createElement:tag=>new Element(tag),addEventListener(){},querySelectorAll(sel){if(sel==='[data-sort]')return sort;if(sel==='button[data-view]')return modes.map(id=>ids[id]);if(sel==='.item')return ids.rows.children.filter(e=>e.classList.contains('item'));return [];}};
  const folders={'':[entry('etc','dir'),entry('home','dir'),entry('mnt','dir')],etc:[entry('hosts')],home:[entry('bubun','dir')],mnt:[entry('ssd','dir')],
    'home/bubun':[entry('alpine','dir'),entry('archive','dir'),entry('.hidden'),entry('readme.txt')],'home/bubun/alpine':[entry('a.txt'),entry('b.txt')],'home/bubun/archive':[]};
  const calls=[];
  const store=()=>{const m=new Map();return {getItem:k=>m.has(k)?m.get(k):null,setItem:(k,v)=>m.set(k,String(v)),removeItem:k=>m.delete(k),map:m};};
  const local=store(),session=store();
  for(const [k,v] of Object.entries(opts.local||{}))local.setItem(k,v);
  const state={locked:false};
  const parent={location:{hash:opts.hash||'#files',replace(){}},history:{replaceState(a,b,url){parent.location.hash=url;}},
    async authFetch(path,options){
      const op=path.replace('api/v1/files/',''),body=JSON.parse(options.body);calls.push(['/api/'+op,body]);
      let status=200,value={ok:true};
      if(op==='root/unlock')value=body.password==='right'?{token:'T'.repeat(43),until:2e9,idle:900}:(status=403,{error:'Incorrect password'});
      else if(op==='root/status')value={active:!state.locked};
      else if(body.root&&state.locked){status=423;value={error:'locked'};}
      else if(op==='list'){const entries=folders[body.path];if(!entries){status=400;value={error:'Not found'};}
        else value={path:body.path,entries,home:opts.oldAgent?'/home/bubun':'home/bubun',storage:{free:1000,total:2000,fstype:'tmpfs',ram:true},writable:true,root:!!body.root};}
      return {status,ok:status===200,json:async()=>value};
    }};
  const window={innerWidth:1400,parent,addEventListener(){}};
  const ctx=vm.createContext({document,window,innerWidth:1400,localStorage:local,sessionStorage:session,location:{hash:''},setTimeout:()=>0,clearTimeout(){},setInterval:()=>0,clearInterval(){},console,URLSearchParams});
  vm.runInContext(script,ctx);
  const run=code=>vm.runInContext(code,ctx);
  assert.equal(run('connected'),true);
  return {run,ids,calls,storage:local.map,parent,state};
}
function entry(name,type='file'){return {name,type,size:100,mtime:0,mode:'-rw-------',link:false};}
test('opens the home folder, browses the whole file system, address parsing, pins',async()=>{
  const {run,ids,storage,parent}=harness();
  await run('startup');
  assert.equal(run('cwd'),'home/bubun');assert.equal(ids.folderTitle.textContent,'Home');
  assert.equal(ids.rows.children.length,3);
  assert.equal(parent.location.hash,'#files/'+encodeURIComponent('/home/bubun'));
  await run("open_('home/bubun/alpine')");
  await run("open_('home/bubun/archive')");
  await run("open_('home/bubun/alpine','history',1)");
  assert.equal(run('cwd'),'home/bubun/alpine');assert.equal(ids.forward.disabled,false);
  await run('refresh()');assert.equal(run('trail.length'),3);
  await run("open_('missing')");assert.equal(run('cwd'),'home/bubun/alpine');
  // Above the home folder, up to "/".
  run('goParent()');await run('startup');await new Promise(r=>setImmediate(r));
  await run("open_('')");assert.equal(ids.folderTitle.textContent,'File system');assert.equal(ids.parent.disabled,true);
  await run("open_('etc')");assert.equal(ids.rows.children.length,1);
  assert.equal(run("parseAddress('/etc')"),'etc');
  assert.equal(run("parseAddress('/')"),'');
  assert.equal(run("parseAddress('~/archive')"),'home/bubun/archive');
  assert.equal(run("parseAddress('~')"),'home/bubun');
  assert.equal(run("parseAddress('../home/bubun')"),'home/bubun');
  assert.equal(run("parseAddress('hosts/../x')"),'etc/x');
  await run("open_('home/bubun/alpine')");
  ids.pinFolder.onclick();assert.deepEqual(JSON.parse(storage.get('valkyrie.files.prefs.v1')).pins,['home/bubun/alpine']);
  ids.viewDetails.onclick();assert.equal(ids.table.dataset.view,'details');
  ids.viewCompact.onclick();assert.equal(ids.table.dataset.view,'compact');
  // Places: home, its folders, the file system, disks under /mnt and the boot USB.
  await new Promise(r=>setImmediate(r));run('renderPlaces()');
  const labels=ids.places.children.map(b=>b.children.at(-1).textContent);
  assert.deepEqual(labels,['Home','alpine','archive','File system','ssd','Boot USB']);
});
test('pins and links from the home-only version still work',async()=>{
  const {run}=harness({local:{'valkyrie.files.prefs.v1':JSON.stringify({pins:['alpine']})},hash:'#files/archive'});
  await run('startup');
  assert.deepEqual([...run('pins')],['home/bubun/alpine']);
  assert.equal(run('cwd'),'home/bubun/archive');
});
test('an agent from before the update keeps the page to the home folder',async()=>{
  const {run,ids}=harness({oldAgent:true});await run('startup');
  assert.equal(run('legacy'),true);assert.equal(run('homeRel'),'');assert.equal(run('cwd'),'');
  assert.equal(ids.folderTitle.textContent,'Home');
  assert.deepEqual(ids.places.children.map(b=>b.children.at(-1).textContent).filter(t=>t==='File system'),[]);
});
test('selection, filtering, copy and cut paste destinations',async()=>{
  const {run,ids,calls}=harness();await run('startup');
  await run("open_('home/bubun/alpine')");
  run("sel.add('a.txt');syncSel();capture('copy')");
  assert.equal(ids.pasteSel.disabled,true);
  await run("open_('home/bubun/archive')");
  assert.equal(ids.pasteSel.disabled,false);
  await run('paste()');
  assert.deepEqual(calls.find(c=>c[0]==='/api/copy')[1],{path:'home/bubun/alpine',names:['a.txt'],dest:'home/bubun/archive'});
  await run("open_('home/bubun/alpine')");
  run("sel.add('b.txt');syncSel();capture('move')");
  await run("open_('home/bubun/archive')");await run('paste()');
  assert.deepEqual(calls.find(c=>c[0]==='/api/move')[1],{path:'home/bubun/alpine',names:['b.txt'],dest:'home/bubun/archive'});
  assert.equal(run('clipboard'),null);
  await run("open_('home/bubun/alpine')");
  run("sel.add('a.txt');syncSel()");
  ids.filter.value='b.txt';ids.filter.oninput();
  assert.equal(run('sel.size'),0);assert.equal(ids.delSel.disabled,true);
});
test('open as root: password, token on every call, banner, and back to normal when it ends',async()=>{
  const {run,ids,calls,state}=harness();await run('startup');
  run("askRoot('etc')");
  ids.rootPw.value='wrong';await ids.rootForm.onsubmit({preventDefault(){}});
  assert.equal(ids.rootErr.textContent,'Incorrect password');assert.equal(run('rootToken'),null);
  ids.rootPw.value='right';await ids.rootForm.onsubmit({preventDefault(){}});
  assert.equal(ids.rootPw.value,'');
  assert.equal(run('rootToken').length,43);assert.equal(ids.rootBar.hidden,false);
  assert.equal(run('cwd'),'etc');assert.equal(run('data.root'),true);
  const list=calls.filter(c=>c[0]==='/api/list').at(-1)[1];assert.equal(list.root,'T'.repeat(43));
  // The agent ends root mode (timeout): the next call returns 423.
  state.locked=true;
  await assert.rejects(run("api('/api/mkdir',{path:'etc',name:'x'})"),/Root mode has ended/);
  assert.equal(run('rootToken'),null);assert.equal(ids.rootBar.hidden,true);
  await new Promise(r=>setImmediate(r));
  assert.equal(calls.filter(c=>c[0]==='/api/list').at(-1)[1].root,undefined);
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
  const {run,parent}=harness();await run('startup');
  await run("open_('home/bubun/alpine')");
  assert.equal(parent.location.hash,'#files/%2Fhome%2Fbubun%2Falpine');
  const again=harness({hash:parent.location.hash});await again.run('startup');
  assert.equal(again.run('cwd'),'home/bubun/alpine');
});
