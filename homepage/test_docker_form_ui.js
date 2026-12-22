// Exercise the actual Compose form helpers with a minimal DOM.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const html = fs.readFileSync(path.join(__dirname, 'templates/views/docker.html'), 'utf8');
const source = [
  html.slice(html.indexOf('function field('), html.indexOf('function textIn(')),
  html.slice(html.indexOf('function hintPath('), html.indexOf('function rowsEnv(')),
  html.slice(html.indexOf('function check(){'), html.indexOf('/* ---- saved projects'))
].join('\n');

function element(tag, cls='', text='') {
  const classes = new Set((cls||'').split(' ').filter(Boolean));
  return {
    tag, textContent: text, children: [], dataset: {}, attrs: {}, value: '',
    classList: {
      add(c) { classes.add(c); },
      toggle(c,on) { if(on) classes.add(c); else classes.delete(c); },
      contains(c) { return classes.has(c); }
    },
    setAttribute(k,v) { this.attrs[k]=v; },
    removeAttribute(k) { delete this.attrs[k]; },
    append(...children) {
      for(const child of children) { child.parentElement=this; this.children.push(child); }
    },
    remove() {
      const p=this.parentElement;
      p.children.splice(p.children.indexOf(this),1);
    },
    querySelector(selector) {
      const c=selector.replace(/^:scope > /,'').slice(1);
      return this.children.find(e=>e.classList.contains(c))||null;
    }
  };
}
function form() {
  const inputs = [], summary = element('div','summary');
  const context = {
    mk: element,
    $: ()=>({value:'pyspark'}),
    projectFolder: ()=>'/media/usb/valkyrie-stacks/pyspark',
    used: [], usedNames: [], cleaned: [],
    document: {
      querySelectorAll(selector) {
        const key=selector.match(/\[data-(\w+)\]/)[1];
        return inputs.filter(i=>key in i.dataset);
      },
      querySelector(selector) { assert.equal(selector,'#dkSetupBody .summary'); return summary; }
    }
  };
  vm.runInNewContext(source, context);
  const input=(key,kind,value)=>{
    const i=element('input');i.dataset[key]=kind;i.value=value;inputs.push(i);return i;
  };
  return {...context,input,summary};
}
test('container name validation shares the note track and clears without deleting help',()=>{
  const f=form(), i=f.input('cname','airflow-setup','a');
  const h=element('span','hint','Must be unique on the server. Empty: pyspark-airflow-setup-1');
  const label=f.field('Container name',i,h);
  f.check();
  const notes=label.querySelector('.field-note');
  assert.equal(label.children.length,3);
  assert.equal(label.children[2],notes);
  assert.equal(notes.children[0],h);
  assert.match(notes.querySelector('.validation').textContent,/at least 2/);
  assert.equal(i.attrs['aria-invalid'],'true');
  assert.equal(i.classList.contains('badin'),true);
  assert.equal(f.summary.textContent,'1 field needs fixing.');
  f.check();
  assert.equal(notes.children.length,2);
  i.value='airflow-setup';f.check();
  assert.deepEqual(notes.children,[h]);
  assert.equal(i.attrs['aria-invalid'],undefined);
  assert.equal(i.classList.contains('badin'),false);
  assert.equal(f.summary.hidden,true);
});
test('advanced field validation and table validation occupy their own note area',()=>{
  const f=form(), memory=f.input('fmt','mem','bad'), env=f.input('env','1','1bad'), dest=f.input('cpath','1','data');
  const label=f.field('Memory limit',memory);
  const a=element('td'), b=element('td');a.append(env);b.append(dest);
  f.check();
  assert.equal(label.children.length,3);
  assert.match(label.children[2].querySelector('.validation').textContent,/512m/);
  assert.match(a.children[1].textContent,/Letters/);
  assert.match(b.children[1].textContent,/Absolute path/);
  assert.equal(f.summary.textContent,'3 fields need fixing.');
  memory.value='512m';env.value='AIRFLOW_HOME';dest.value='/data';f.check();
  assert.equal(label.children[2].children.length,0);
  assert.equal(a.children.length,1);
  assert.equal(b.children.length,1);
  assert.equal(f.summary.hidden,true);
});
test('path hint updates in place without duplicate or stale messages',()=>{
  const f=form(), td=element('td');td.append(element('input'));
  f.hintPath(td,'./airflow-data/dags');
  assert.equal(td.children[1].textContent,'→ /media/usb/valkyrie-stacks/pyspark/airflow-data/dags');
  f.hintPath(td,'/tmp/data');
  assert.equal(td.children.length,2);
  assert.equal(td.children[1].textContent,'In RAM: gone after a reboot.');
  f.hintPath(td,'/mnt/disk/data');
  assert.equal(td.children.length,2);
  assert.equal(td.children[1].textContent,'');
});
