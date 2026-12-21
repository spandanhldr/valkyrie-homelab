// Simulate the real New VM form controller with a minimal DOM and API.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const html = fs.readFileSync(path.join(__dirname, 'pages/vms.html'), 'utf8');
const source = html.split('/* ---- new VM ---- */')[1].split('/* ---- ISO upload ---- */')[0];

function form(overrides = {}) {
  const controls = new Map(), sent = [], notices = [];
  const $ = id => {
    if (!controls.has(id)) {
      const element = {value: '', checked: false, disabled: false, hidden: false, options: [],
        addEventListener(name, cb) { this['on'+name] = cb; },
        querySelector() { return {}; }, replaceChildren(...opts) { this.options = opts; },
        focus() {}, showModal() { this.open = true; }, close() { this.open = false; }};
      controls.set(id, element);
    }
    return controls.get(id);
  };
  const caps = {create_options: true, create_autostart: true, uefi: true, secure_boot: true, tpm: true, bridge: true, kvm: true, cpus: 6, ...overrides};
  const context = {$, caps, data: {isos: []}, storeList: () => caps.store_list || [{id: 'ram', available: true}],
    storeOpts: () => [], storeLabel: x => x, el: () => ({}),
    toast: x => notices.push(x), api: async (method, route, body) => sent.push({method, route, body}),
    refresh: async () => {}};
  vm.runInNewContext(source, context);
  $('newVm').onclick();
  return {$, caps, sent, notices, submit: () => $('form').onsubmit({preventDefault(){}})};
}
test('unified form defaults and UEFI checkboxes', async () => {
  const {$, sent, submit} = form();
  assert.equal($('editor').open, true);
  assert.equal($('f_firmware').value, 'bios');
  assert.equal($('f_secure_boot').checked, false);
  assert.equal($('f_secure_boot').disabled, true);
  assert.equal($('f_tpm').checked, false);
  assert.equal($('f_disk_bus').value, 'virtio');
  $('f_firmware').value = 'uefi'; $('f_firmware').onchange();
  assert.equal($('f_secure_boot').checked, true);
  assert.equal($('f_secure_boot').disabled, false);
  $('f_secure_boot').checked = false;
  $('f_tpm').checked = true;
  $('f_disk_bus').value = 'sata'; $('f_nic_model').value = 'e1000';
  $('f_guest').value = 'windows'; $('f_clock').value = 'localtime';
  $('f_video').value = 'vga'; $('f_sound').value = 'ich9'; $('f_hyperv').checked = true;
  $('f_name').value = 'win7';
  await submit();
  const body = JSON.parse(JSON.stringify(sent[0].body));
  assert.equal(body.firmware, 'uefi');
  assert.equal(body.os, 'windows');
  assert.deepEqual(body.options, {secure_boot:false, tpm:true, disk_bus:'sata', nic_model:'e1000', clock:'localtime', video:'vga', sound:'ich9', hyperv:true, autostart:false});
  assert.equal(body.memory, 2048);
  $('newVm').onclick();
  assert.equal($('f_tpm').checked, false);
  assert.equal($('f_guest').value, 'linux');
  assert.equal($('f_secure_boot').checked, false);
});
test('unsupported options and no-network mode are disabled', async () => {
  const {$, sent, submit} = form({secure_boot:false,tpm:false,kvm:false});
  $('f_firmware').value = 'uefi'; $('f_firmware').onchange();
  assert.equal($('f_secure_boot').disabled, true);
  assert.equal($('f_secure_boot').checked, false);
  assert.equal($('f_tpm').disabled, true);
  assert.equal($('f_hyperv').disabled, true);
  assert.match($('firmwareHint').textContent, /ovmf.*swtpm/);
  $('f_net').value = 'none'; $('f_net').onchange();
  assert.equal($('f_nic_model').disabled, true);
  await submit();
  assert.equal(sent[0].body.network, 'none');
  assert.equal(sent[0].body.options.tpm, false);
});
test('BIOS clears Secure Boot and TPM stays independent', () => {
  const {$} = form();
  $('f_firmware').value = 'uefi'; $('f_firmware').onchange();
  $('f_tpm').checked = true;
  $('f_firmware').value = 'bios'; $('f_firmware').onchange();
  assert.equal($('f_secure_boot').checked, false);
  assert.equal($('f_tpm').checked, true);
  $('f_firmware').value = 'uefi'; $('f_firmware').onchange();
  assert.equal($('f_secure_boot').checked, true);
});
test('old agent gives a clear update message rather than silently ignoring hardware', () => {
  const {$, notices} = form({create_options:false});
  assert.notEqual($('editor').open, true);
  assert.match(notices[0], /Update the Core/);
});

test('autostart works for disk-backed VMs, not RAM', async () => {
  const {$, sent, submit} = form({store_list:[{id:'disk:data',available:true},{id:'ram',available:true}]});
  assert.equal($('f_storage').value,'disk:data');
  assert.equal($('f_autostart').checked,false);
  assert.equal($('f_autostart').disabled,false);
  $('f_autostart').checked = true;
  await submit();
  assert.equal(sent[0].body.options.autostart,true);
  $('f_storage').value = 'ram'; $('f_storage').onchange();
  assert.equal($('f_autostart').disabled,true);
  assert.equal($('f_autostart').checked,false);
  assert.match($('autostartLabel').title,/RAM VMs disappear/);
  await submit();
  assert.equal(sent[1].body.options.autostart,false);
  $('f_storage').value = 'disk:data'; $('f_storage').onchange();
  assert.equal($('f_autostart').disabled,false);
  assert.equal($('f_autostart').checked,false);
  $('f_autostart').checked = true; $('newVm').onclick();
  assert.equal($('f_autostart').checked,false);
});
test('previous core can still create VMs but cannot submit unknown autostart option', async () => {
  const {$, sent, submit} = form({create_autostart:false,store_list:[{id:'disk:data',available:true}]});
  assert.equal($('f_autostart').disabled,true);
  assert.match($('autostartLabel').title,/Update Core/);
  await submit();
  assert.equal('autostart' in sent[0].body.options,false);
});
