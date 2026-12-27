"""Optional browser regression for the Watchdog page and its workflow editor, with fixture
responses (no live hardware).
Run: VALKYRIE_TEST_BROWSER=1 VALKYRIE_TEST_CHROMIUM=/usr/bin/chromium python -m unittest test_watchdog_browser
"""
import json
import os
import re
import unittest
from pathlib import Path

BASE = Path(__file__).parent

STUB = '''<script>
window.sent=[];
let saved=[];
const targets={projects:[{name:'jellyfin',storage:'disk:ssd',label:'SSD'}],containers:[{name:'jellyfin',state:'running',project:'jellyfin'},{name:'nextcloud',state:'running'}],
  vms:[{name:'win11',state:'running'}],services:['nginx','samba'],disks:[{name:'nvme0n1',label:'690 NEO Pro'}],mounts:['/','/media/usb','/mnt/disk-nvme0n1p1'],admin:'admin',kinds:[]};
const now=()=>Math.floor(Date.now()/1000);
function item(m){const c={...m.check};delete c.secret;
  const flow=JSON.parse(JSON.stringify(m.flow));for(const n of flow.nodes){if(n.type==='webhook'){n.has_secret=!!n.url||!!n.has_secret;n.host='ntfy.sh';delete n.url;}if(n.secret){n.has_secret=true;delete n.secret;}}
  return {...m,check:c,flow,summary:m.check.kind.toUpperCase()+' summary',state:m.enabled?'down':'paused',detail:'Connection refused',action:'',checked:now()-30,
    since:now()-600,has_secret:!!m.check.secret,running:false,last_run:{id:1,branch:'down',status:'failed',started:now()-500,ended:now()-499},uptime_24h:0.9731,uptime_7d:0.99,avg_ms:42.5,
    bar:Array.from({length:48},(_,i)=>i<5?-1:i%9===0?0:i%7===0?0.5:1),mount_path:'',mounted:false};}
window.authFetch=async (path,opts={})=>{
  const ok=o=>new Response(JSON.stringify(o));
  if(path.endsWith('watchdog/targets'))return ok(targets);
  if(path.includes('watchdog/history')){return ok({step:300,uptime:0.97,avg_ms:40,
     points:Array.from({length:288},(_,i)=>({t:now()-86400+i*300,n:i<20?0:5,up:i%40===0?0:1,avg_ms:i<20?0:30+(i%17),max_ms:60})),
     events:[{at:now()-600,id:'web',name:'Web',type:'down',text:'Down: Connection refused'}],
     runs:[{id:7,monitor:'nextcloud-web',branch:'down',started:now()-600,ended:now()-598,status:'failed',
       steps:[{node:'n2',type:'notify',ok:true,port:'next',text:'Notification: Nextcloud web is DOWN'},{node:'n3',type:'restart',ok:false,port:'next',text:'Restart failed: container nextcloud (no such container)'}]}]});}
  if(opts.body)sent.push({path,body:JSON.parse(opts.body)});
  if(path.endsWith('watchdog/test')){const b=JSON.parse(opts.body);if(b.password!=='admin')return new Response('{"error":"Wrong password."}',{status:403});if(b.flow){if(!b.monitor.flow.nodes.length)return new Response('{"error":"The workflow needs exactly one trigger."}',{status:400});const first=b.monitor.flow.edges.find(e=>e.from==='trigger'&&e.port==='down');return ok({ok:true,run:{id:1,monitor:b.monitor.id,branch:'down',manual:true,started:Math.floor(Date.now()/1000),ended:Math.floor(Date.now()/1000),status:'failed',steps:[{node:'trigger',type:'trigger',ok:true,port:'down',text:'Connection refused — the failure output runs'}].concat(first?[{node:first.to,type:'x',ok:false,port:'next',text:'Test step failed here'}]:[])}});}
  return ok(b.node?{ok:true,detail:'Notification: test sent'}:{ok:false,detail:'Connection refused',ms:0});}
  if(path.endsWith('watchdog/run'))return ok({ok:true,run:9});
  if(path.endsWith('watchdog/save')){const b=JSON.parse(opts.body);if(b.password!=='admin')return new Response('{"error":"Wrong password."}',{status:403});
     const m=item(b.monitor);saved=saved.filter(x=>x.id!==m.id);saved.push(m);return ok({ok:true});}
  if(path.endsWith('watchdog'))return ok({monitors:saved,events:[],counts:{up:0,down:saved.filter(m=>m.enabled).length,paused:saved.filter(m=>!m.enabled).length,pending:0},
     kinds:['http','tcp','ping','dns','container','vm','service','disk_space','smart','mount','smb','command']});
  return ok({ok:true});
};
</script>'''


def fixture():
    css = re.search(r'<style>(.*?)</style>', (BASE/'templates/index.html').read_text(), re.S).group(1)
    flow = (BASE/'templates/views/watchdog_flow.html').read_text()
    view = (BASE/'templates/views/watchdog.html').read_text().replace('id="wdView" hidden', 'id="wdView"')
    view = view.replace('{% include "views/watchdog_flow.html" %}', flow)
    view = re.sub(r'\{%\s*(end)?verbatim\s*%\}', '', view)
    assert '{%' not in view
    return '<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><style>'+css+'body{display:block;padding:18px}</style>'+STUB+view+'<script>watchdogView.open()</script>'


@unittest.skipUnless(os.environ.get('VALKYRIE_TEST_BROWSER') == '1', 'opt-in Chromium test')
class WatchdogBrowserTests(unittest.TestCase):
    def test_workflow_editor(self):
        try:
            from playwright.sync_api import sync_playwright
        except ImportError:
            self.skipTest('Playwright not installed')
        with sync_playwright() as p:
            executable = Path(os.environ.get('VALKYRIE_TEST_CHROMIUM', p.chromium.executable_path))
            if not executable.is_file():
                self.skipTest('Chromium unavailable')
            browser = p.chromium.launch(headless=True, executable_path=str(executable), args=['--no-sandbox'])
            try:
                page = browser.new_page(viewport={'width': 1600, 'height': 900})
                errors, dialogs = [], []
                page.on('pageerror', lambda e: errors.append(str(e)))
                page.on('dialog', lambda d: (dialogs.append(d.message), d.accept()))
                page.set_content(fixture())
                page.get_by_text('No monitors yet', exact=False).wait_for()
                sent = lambda: page.evaluate('sent')
                node = lambda title: page.locator('.wf-node', has=page.locator('.wf-ntitle', has_text=title))

                # A new monitor starts with the trigger and a notification on each branch.
                page.locator('#wdNew').click()
                page.locator('#wfEditor[open]').wait_for()
                self.assertEqual(page.locator('.wf-node').count(), 3)
                self.assertEqual(page.locator('#wfWires path.hit').count(), 2)
                for label in ('On success', 'On failure'):
                    page.locator('.wf-plabel', has_text=label).wait_for()
                page.locator('#wfPanel:not([hidden])').wait_for()  # the trigger's settings open for a new monitor
                page.locator('.wf-type', has_text='Website / HTTP').click()
                page.locator('#wfPBody input[type=url]').fill('https://cloud.local/status.php')
                page.locator('#wfName').fill('Nextcloud web')
                self.assertIn('GET https://cloud.local/status.php', node('When checked').inner_text())

                # Select the failure notification, add a Restart after it from the palette.
                notes = page.locator('.wf-node', has=page.locator('.wf-ntitle', has_text='Notification'))
                notes.nth(1).click()
                page.locator('#wfPList .wf-pitem[data-type=restart]').click()
                page.locator('#wfPBody select').last.select_option(label='Container nextcloud')
                page.locator('#wfPBody .wf-chip', has_text='Container nextcloud').wait_for()
                self.assertEqual(page.locator('#wfWires path.hit').count(), 3)

                # Drag a wire from "On failure" to empty canvas: the quick menu adds a guard.
                port = node('When checked').locator('.wf-port.out').nth(1)
                box = port.bounding_box()
                page.mouse.move(box['x']+7, box['y']+7)
                page.mouse.down()
                page.mouse.move(box['x']+200, box['y']+330, steps=8)
                page.mouse.up()
                page.locator('#wfQuick').wait_for()
                page.locator('#wfQuick .wf-pitem[data-type=guard]').click()
                page.locator('#wfPBody select').last.select_option(label='Project jellyfin · SSD')
                self.assertEqual(page.locator('#wfWires path.hit').count(), 4)
                # The quick menu after a success-branch port offers no guard.
                page.locator('#wfPClose').click()

                # Drag a webhook from the palette onto the canvas, then wire Restart → webhook.
                canvas = page.locator('#wfCanvas').bounding_box()
                page.locator('#wfPList .wf-pitem[data-type=webhook]').drag_to(page.locator('#wfCanvas'), target_position={'x': canvas['width']-300, 'y': 120})
                page.locator('#wfPBody select').first.select_option('discord')
                page.locator('#wfPBody input[type=url]').fill('https://discord.com/api/webhooks/1/secret-token')
                page.locator('#wfPClose').click()
                page.locator('#wfFit').click()
                if os.environ.get('VALKYRIE_WD_SCREENSHOT'):
                    page.screenshot(path=os.environ['VALKYRIE_WD_SCREENSHOT'].replace('.png', '-canvas.png'))
                rport = node('Restart').locator('.wf-port.out').first.bounding_box()
                target = node('Send a message').bounding_box()
                page.mouse.move(rport['x']+7, rport['y']+7)
                page.mouse.down()
                page.mouse.move(target['x']+100, target['y']+30, steps=10)
                page.mouse.up()
                self.assertEqual(page.locator('#wfWires path.hit').count(), 5)
                # A wire back to the restart would be a circle: refused.
                wport = node('Send a message').locator('.wf-port.out').first.bounding_box()
                rbox = node('Restart').bounding_box()
                page.mouse.move(wport['x']+7, wport['y']+7)
                page.mouse.down()
                page.mouse.move(rbox['x']+100, rbox['y']+30, steps=10)
                page.mouse.up()
                page.get_by_text('That would make a circle', exact=False).wait_for()
                self.assertEqual(page.locator('#wfWires path.hit').count(), 5)

                # Test a step: asks for the password once.
                notes.first.click()
                page.locator('#wfPFoot button', has_text='Run current node').click()
                page.locator('#wfPw[open]').wait_for()
                page.locator('#wfPwInput').fill('admin')
                page.locator('#wfPwForm button.primary').click()
                page.get_by_text('✓ Notification: test sent').wait_for()
                self.assertEqual(sent()[-1]['body']['node'], 'n1')

                # Save: the whole workflow goes to the agent.
                page.locator('#wfSave').click()
                page.get_by_text('Saved ✓').wait_for()
                body = sent()[-1]['body']
                m = body['monitor']
                self.assertEqual((body['old'], m['id'], m['name']), ('', 'nextcloud-web', 'Nextcloud web'))
                self.assertEqual(m['check']['url'], 'https://cloud.local/status.php')
                types = {n['id']: n['type'] for n in m['flow']['nodes']}
                self.assertEqual(sorted(types.values()), ['guard', 'notify', 'notify', 'restart', 'trigger', 'webhook'])
                edges = {(e['from'], e['port'], types[e['to']]) for e in m['flow']['edges']}
                self.assertIn(('trigger', 'down', 'guard'), edges)
                self.assertIn(('trigger', 'up', 'notify'), edges)
                restart = next(n for n in m['flow']['nodes'] if n['type'] == 'restart')
                self.assertEqual(restart['targets'], [{'kind': 'container', 'name': 'nextcloud'}])
                self.assertIn((restart['id'], 'next', 'webhook'), edges)
                hook = next(n for n in m['flow']['nodes'] if n['type'] == 'webhook')
                self.assertEqual((hook['service'], hook['url']), ('discord', 'https://discord.com/api/webhooks/1/secret-token'))
                trig = next(n for n in m['flow']['nodes'] if n['type'] == 'trigger')
                self.assertEqual(set(trig), {'id', 'type', 'x', 'y'})

                # After saving, the webhook address is hidden; removing a wire works.
                node('Send a message').click()
                page.get_by_text('Saved — hidden', exact=False).wait_for()
                page.locator('#wfPClose').click()
                page.locator('#wfFit').click()
                page.locator('#wfWires path.hit').first.dispatch_event('pointerdown')
                page.locator('.wf-delwire').wait_for(state='attached')
                page.locator('#wfCanvas').focus()
                page.keyboard.press('Delete')
                self.assertEqual(page.locator('#wfWires path.hit').count(), 4)
                page.locator('#wfSave').click()
                page.get_by_text('Saved ✓').wait_for()
                hook = next(n for n in sent()[-1]['body']['monitor']['flow']['nodes'] if n['type'] == 'webhook')
                self.assertTrue(hook.get('has_secret') and 'url' not in hook, hook)

                # Runs: shown on the canvas with the result of each step.
                page.locator('#wfRunsBtn').click()
                page.locator('.wf-run').first.click()
                page.locator('.wf-badge.bad').wait_for()
                page.get_by_text('no such container', exact=False).first.wait_for()
                page.locator('#wfRunsClose').click()
                # Test the whole workflow, also with unsaved changes: the editor's workflow is sent as it is.
                page.locator('#wfName').fill('Nextcloud web (edited)')
                self.assertEqual(page.locator('.wf-top .wf-btn', has_text='Run').all_inner_texts(), ['Run history', '▶ Run workflow'])
                page.locator('#wfRunBtn').click()
                # A plain explanation first: what is checked, and each step that would really happen per result.
                page.locator('#wfTest[open]').wait_for()
                plan = page.locator('#wfTest').inner_text()
                for text in ('Run workflow', 'checks GET https://cloud.local/status.php once', 'If the check passes',
                             'Nothing is connected to On success', 'If the check fails', 'Restarts nextcloud', 'really happens',
                             'jellyfin: left as they are by a test', 'Waits are skipped'):
                    self.assertIn(text.lower(), plan.lower())
                page.locator('#wfTestCancel').click()  # cancelling sends nothing
                self.assertNotIn('flow', sent()[-1]['body'])
                # Choosing only the On success nodes changes the explanation.
                page.locator('#wfRunBtn').click()
                page.locator('#wfTest label', has_text='On success only').click()
                self.assertIn('as if', page.locator('#wfTestLead').inner_text())
                self.assertIn('Nothing is connected to On success', page.locator('#wfTestPlan').inner_text())
                page.locator('#wfTest label', has_text='Check first').click()
                page.locator('#wfTestGo').click()
                page.get_by_text('1 node failed', exact=False).wait_for()
                body = sent()[-1]['body']
                self.assertEqual((body['flow'], body['monitor']['id'], body['monitor']['name']), ('auto', 'nextcloud-web', 'Nextcloud web (edited)'))
                self.assertFalse(page.locator('#wfRuns').is_hidden())
                page.locator('.wf-pill.test').first.wait_for()
                page.locator('.wf-badge.bad').first.wait_for()  # the failed step is marked on the canvas
                page.get_by_text('Test step failed here', exact=False).first.wait_for()
                page.locator('#wfRunsClose').click()

                # Same name again and a name without Latin letters: unique IDs are made up.
                page.locator('#wfBack').click()
                page.locator('.wd-row').wait_for()
                for name, want in (('Nextcloud web', 'nextcloud-web-2'), ('নাস শেয়ার', 'monitor')):
                    page.locator('#wdNew').click()
                    page.locator('#wfEditor[open]').wait_for()
                    page.locator('.wf-type', has_text='Ping').click()
                    page.locator('#wfPBody input').first.fill('192.168.1.10')
                    page.locator('#wfName').fill(name)
                    page.locator('#wfSave').click()
                    page.locator('#wfPw[open]').wait_for()  # each editor session asks once
                    page.locator('#wfPwInput').fill('admin')
                    page.locator('#wfPwForm button.primary').click()
                    page.get_by_text('Saved ✓').wait_for()
                    self.assertEqual(sent()[-1]['body']['monitor']['id'], want)
                    page.locator('#wfBack').click()
                # Back on the list: tags describe the workflow; pausing keeps the secrets.
                page.locator('.wd-row').first.wait_for()
                row = page.locator('.wd-row').first.inner_text()
                self.assertIn('keeps 1 stopped', row)
                self.assertIn('✗ bell, restart, message', row)
                self.assertNotIn('✓', row)  # the success wire was removed above
                page.locator('.wd-row').first.click()
                page.locator('#wdDActs').get_by_role('button', name='Pause').click()
                page.locator('#wdCPassword').fill('admin')
                page.locator('#wdCGo').click()
                page.locator('#wdDActs').get_by_role('button', name='Resume').wait_for()
                body = sent()[-1]['body']
                hook = next(n for n in body['monitor']['flow']['nodes'] if n['type'] == 'webhook')
                self.assertEqual((body['monitor']['enabled'], hook.get('has_secret'), 'host' in hook), (False, True, False))
                page.locator('#wdDClose').click()

                # Phone width: nothing overflows; the palette opens from "+ Add step".
                page.set_viewport_size({'width': 390, 'height': 844})
                page.locator('.wd-row').first.get_by_role('button', name='Edit workflow').click()
                page.locator('#wfEditor[open]').wait_for()
                self.assertTrue(page.locator('#wfPalette').is_hidden())
                page.locator('#wfAddMobile').click()
                self.assertTrue(page.locator('#wfPalette').is_visible())
                page.locator('#wfPList .wf-pitem[data-type=wait]').click()
                page.locator('#wfPanel:not([hidden])').wait_for()
                self.assertTrue(page.evaluate('document.getElementById("wfEditor").scrollWidth <= innerWidth+1'))
                if os.environ.get('VALKYRIE_WD_SCREENSHOT'):
                    page.screenshot(path=os.environ['VALKYRIE_WD_SCREENSHOT'])
                self.assertEqual(errors, [])
            finally:
                browser.close()

    def test_check_step_and_rail(self):
        """A Check step anywhere in the flow (Passed / Failed), and the step list collapsing to icons."""
        try:
            from playwright.sync_api import sync_playwright
        except ImportError:
            self.skipTest('Playwright not installed')
        with sync_playwright() as p:
            executable = Path(os.environ.get('VALKYRIE_TEST_CHROMIUM', p.chromium.executable_path))
            if not executable.is_file():
                self.skipTest('Chromium unavailable')
            browser = p.chromium.launch(headless=True, executable_path=str(executable), args=['--no-sandbox'])
            try:
                page = browser.new_page(viewport={'width': 1600, 'height': 900})
                errors = []
                page.on('pageerror', lambda e: errors.append(str(e)))
                page.set_content(fixture())
                sent = lambda: page.evaluate('sent')
                node = lambda title: page.locator('.wf-node', has=page.locator('.wf-ntitle', has_text=title))
                page.locator('#wdNew').click()
                page.locator('#wfEditor[open]').wait_for()
                page.locator('.wf-type', has_text='TCP port').click()
                page.locator('#wfPBody .wf-row input').first.fill('192.168.1.50')
                page.locator('#wfPBody .wf-row input').nth(1).fill('445')
                page.locator('#wfName').fill('NAS share')
                # Checks come first in the step list.
                self.assertEqual(page.locator('#wfPList h4').first.inner_text().lower(), 'checks')
                # After the failure notification: check the router, then branch.
                page.locator('.wf-node', has=page.locator('.wf-ntitle', has_text='Notification')).nth(1).click()
                page.locator('#wfPList .wf-pitem[data-type=check]').click()
                chk = node('Check something')
                self.assertEqual(chk.locator('.wf-plabel').all_inner_texts(), ['Passed', 'Failed'])
                self.assertEqual(page.locator('#wfPBody .wf-type').count(), 12)  # every check type
                page.locator('#wfPBody .wf-type', has_text='Ping').click()
                page.locator('#wfPBody input').nth(1).fill('192.168.1.1')
                self.assertNotIn('Mount it', page.locator('#wfPBody').inner_text())
                page.locator('#wfPFoot button', has_text='Run current node').click()
                page.locator('#wfPwInput').fill('admin')
                page.locator('#wfPwForm button.primary').click()
                page.locator('#wfPBody .wf-res.ok').wait_for()
                self.assertEqual(sent()[-1]['body']['node'], 'n3')
                # On "Failed": a notification that the whole network is down.
                plus = chk.locator('.wf-plus').nth(1)
                plus.click()
                page.locator('#wfQuick .wf-pitem[data-type=notify]').click()
                page.locator('#wfPBody label', has_text='Title').locator('input').fill('Network down: {{name}}')
                page.locator('#wfSave').click()
                page.get_by_text('Saved ✓').wait_for()
                m = sent()[-1]['body']['monitor']
                c = next(n for n in m['flow']['nodes'] if n['type'] == 'check')
                self.assertEqual((c['check']['kind'], c['check']['host'], c['timeout']), ('ping', '192.168.1.1', 10))
                self.assertIn({'from': 'n2', 'port': 'next', 'to': c['id']}, m['flow']['edges'])
                self.assertTrue(any(e['from'] == c['id'] and e['port'] == 'failed' for e in m['flow']['edges']))
                # The list's summary names only actions: a check node adds no empty item.
                tag = page.evaluate("()=>{const t=document.querySelector('.wd-tag.fail');return t?t.textContent:''}")
                if tag:
                    self.assertNotIn(', ,', tag)
                    self.assertFalse(tag.startswith('✗ ,'), tag)

                # The step list collapses to a rail of icons that still adds steps, and stays so.
                page.locator('#wfPClose').click()
                page.locator('#wfPCollapse').click()
                self.assertLess(page.locator('#wfPalette').bounding_box()['width'], 80)
                self.assertTrue(page.locator('#wfPSearch').is_hidden())
                # The arrow sits on the list's edge, half-way down.
                page.wait_for_timeout(300)  # it slides along
                arrow, pal = page.locator('#wfPCollapse').bounding_box(), page.locator('#wfPalette').bounding_box()
                self.assertLess(abs(arrow['x'] + arrow['width'] / 2 - (pal['x'] + pal['width'])), 4, (arrow, pal))
                self.assertLess(abs(arrow['y'] + arrow['height'] / 2 - (pal['y'] + pal['height'] / 2)), 4)
                self.assertEqual(page.locator('#wfPCollapse').get_attribute('aria-label'), 'Expand the node list')
                before = page.locator('.wf-node').count()
                page.locator('#wfPList .wf-pitem[data-type=wait]').click()
                self.assertEqual(page.locator('.wf-node').count(), before + 1)
                page.on('dialog', lambda d: d.accept())  # close without saving the extra Wait
                page.locator('#wfBack').click()
                page.locator('#wdNew').click()
                page.locator('#wfEditor[open]').wait_for()
                self.assertIn('rail', page.locator('#wfPalette').get_attribute('class'))  # remembered
                page.locator('#wfPCollapse').click()
                self.assertGreater(page.locator('#wfPalette').bounding_box()['width'], 200)
                self.assertEqual(errors, [])
            finally:
                browser.close()

    def test_http_check_options(self):
        """HTTP: every method, authentication, headers, a body and answer checks; DNS records; ping count."""
        try:
            from playwright.sync_api import sync_playwright
        except ImportError:
            self.skipTest('Playwright not installed')
        with sync_playwright() as p:
            executable = Path(os.environ.get('VALKYRIE_TEST_CHROMIUM', p.chromium.executable_path))
            if not executable.is_file():
                self.skipTest('Chromium unavailable')
            browser = p.chromium.launch(headless=True, executable_path=str(executable), args=['--no-sandbox'])
            try:
                page = browser.new_page(viewport={'width': 1600, 'height': 900})
                errors = []
                page.on('pageerror', lambda e: errors.append(str(e)))
                page.set_content(fixture())
                sent = lambda: page.evaluate('sent')
                f = lambda label, tag='input': page.locator('#wfPBody label', has_text=label).locator(tag).first
                page.locator('#wdNew').click()
                page.locator('#wfEditor[open]').wait_for()
                page.locator('#wfName').fill('API')
                page.locator('.wf-type', has_text='Website').click()
                f('Address').fill('https://api.example.com/health')
                methods = f('Method', 'select').locator('option').all_inner_texts()
                self.assertEqual(methods, ['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS'])
                self.assertNotIn('Request body', page.locator('#wfPBody').inner_text())
                f('Method', 'select').select_option('POST')
                f('Type', 'select').select_option('basic')
                f('User name').fill('admin')
                f('Password').fill('s3cret')
                page.locator('#wfPBody button', has_text='+ Header').click()
                page.locator('#wfPBody .wf-inl input').nth(0).fill('X-Env')
                page.locator('#wfPBody .wf-inl input').nth(1).fill('prod')
                f('Body (optional)', 'textarea').fill('{"ping": true}')
                page.locator('#wfPBody .wf-inl select').select_option('1')
                page.locator('#wfPBody .wf-inl input').nth(2).fill('error')
                f('JSON value at').fill('data.state')
                f('must equal').fill('ok')
                f('Certificate valid').fill('14')
                page.locator('#wfSave').click()
                page.locator('#wfPwInput').fill('admin')
                page.locator('#wfPwForm button.primary').click()
                page.get_by_text('Saved ✓').wait_for()
                c = sent()[-1]['body']['monitor']['check']
                self.assertEqual({k: c.get(k) for k in ('method', 'auth', 'username', 'secret', 'headers', 'body', 'keyword', 'keyword_absent', 'json_path', 'json_value', 'cert_days')},
                                 {'method': 'POST', 'auth': 'basic', 'username': 'admin', 'secret': 's3cret', 'headers': [{'name': 'X-Env', 'value': 'prod'}],
                                  'body': '{"ping": true}', 'keyword': 'error', 'keyword_absent': True, 'json_path': 'data.state', 'json_value': 'ok', 'cert_days': 14})
                # Saved: the password is not shown again; another kind of authentication needs a new one.
                self.assertEqual(f('Password').input_value(), '')
                self.assertIn('Saved', f('Password').get_attribute('placeholder'))
                f('Type', 'select').select_option('bearer')
                self.assertEqual(f('Token').get_attribute('placeholder'), 'eyJhbGciOi…')
                f('Type', 'select').select_option('basic')
                self.assertIn('Saved', f('Password').get_attribute('placeholder'))
                # Back to GET without authentication: nothing stale is sent.
                f('Method', 'select').select_option('GET')
                f('Type', 'select').select_option('')
                page.locator('#wfSave').click()
                page.get_by_text('Saved ✓').wait_for()
                c = sent()[-1]['body']['monitor']['check']
                for k in ('body', 'auth', 'username', 'secret'):
                    self.assertNotIn(k, c)

                # DNS: more record types; ping: several pings with some loss allowed.
                page.locator('.wf-type', has_text='DNS').click()
                rec = f('Record', 'select')
                self.assertEqual(rec.locator('option').count(), 7)
                rec.select_option('MX')
                self.assertIn('must contain', page.locator('#wfPBody').inner_text())
                page.locator('.wf-type', has_text='Ping').click()
                self.assertEqual(f('Pings to send').input_value(), '1')
                f('Pings to send').fill('5')
                f('Lost pings allowed').fill('20')
                f('Host or IP').fill('192.168.1.1')
                page.locator('#wfSave').click()
                page.get_by_text('Saved ✓').wait_for()
                c = sent()[-1]['body']['monitor']['check']
                self.assertEqual((c['kind'], c['count'], c['max_loss']), ('ping', 5, 20))
                self.assertEqual(errors, [])
            finally:
                browser.close()


@unittest.skipUnless(os.environ.get('VALKYRIE_TEST_BROWSER') == '1', 'opt-in Chromium test')
class WatchdogTabletTests(unittest.TestCase):
    """Chrome on an Android tablet in landscape: touch only, the sidebar collapsed."""

    def test_tablet_touch(self):
        try:
            from playwright.sync_api import sync_playwright
        except ImportError:
            self.skipTest('Playwright not installed')
        with sync_playwright() as p:
            executable = Path(os.environ.get('VALKYRIE_TEST_CHROMIUM', p.chromium.executable_path))
            if not executable.is_file():
                self.skipTest('Chromium unavailable')
            browser = p.chromium.launch(headless=True, executable_path=str(executable), args=['--no-sandbox'])
            try:
                ctx = browser.new_context(viewport={'width': 1175, 'height': 720}, device_scale_factor=2, is_mobile=True, has_touch=True,
                                          user_agent='Mozilla/5.0 (Linux; Android 14; Tablet) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36')
                page = ctx.new_page()
                errors = []
                page.on('pageerror', lambda e: errors.append(str(e)))
                page.on('dialog', lambda d: d.accept())
                page.set_content(fixture().replace('<script>watchdogView.open()</script>',
                                                   '<script>document.documentElement.classList.add("sidebar-collapsed");watchdogView.open()</script>'))
                cdp = ctx.new_cdp_session(page)

                touch_id = [100]

                def drag(x1, y1, x2, y2, steps=10):
                    touch_id[0] += 1  # every finger gets its own ID, as on a real tablet
                    tid = touch_id[0]
                    cdp.send('Input.dispatchTouchEvent', {'type': 'touchStart', 'touchPoints': [{'x': x1, 'y': y1, 'id': tid}]})
                    for i in range(1, steps + 1):
                        cdp.send('Input.dispatchTouchEvent', {'type': 'touchMove', 'touchPoints': [{'x': x1 + (x2 - x1) * i / steps, 'y': y1 + (y2 - y1) * i / steps, 'id': tid}]})
                    cdp.send('Input.dispatchTouchEvent', {'type': 'touchEnd', 'touchPoints': []})
                    page.wait_for_timeout(100)

                node = lambda title: page.locator('.wf-node', has=page.locator('.wf-ntitle', has_text=title))
                wires = lambda: page.locator('#wfWires path.hit').count()
                page.locator('#wdNew').tap()
                page.locator('#wfEditor[open]').wait_for()
                # The canvas keeps the whole width: the settings float over it, the step list is closed.
                canvas = page.locator('#wfCanvas').bounding_box()
                self.assertGreater(canvas['width'], 1050)
                rail = page.locator('#wfPalette').bounding_box()  # the step list starts as a rail of icons
                self.assertLess(rail['width'], 80)
                self.assertIn('rail', page.locator('#wfPalette').get_attribute('class'))
                panel = page.locator('#wfPanel').bounding_box()
                self.assertGreaterEqual(panel['width'], 360)  # never squeezed by the dashboard's own sidebar styles
                self.assertIn('Pinch to zoom', page.locator('.wf-hint').inner_text())
                # The whole settings panel is on screen, its buttons included (not under the
                # browser's address bar), and the ID is out of the way under Advanced.
                foot = page.locator('#wfPFoot').bounding_box()
                self.assertLessEqual(foot['y'] + foot['height'], 720)
                page.locator('#wfPBody details summary', has_text='Advanced: monitor ID').wait_for(state='attached')
                self.assertTrue(page.locator('#wfPBody details input').is_hidden())
                # Saving without a name points at the name box.
                page.locator('#wfSave').tap()
                self.assertIn('bad', page.locator('#wfName').get_attribute('class'))
                page.get_by_text('Give the monitor a name', exact=False).wait_for()
                page.locator('.wf-type', has_text='Ping').tap()
                nums = page.locator('#wfPBody input[type=number]')
                self.assertEqual([nums.nth(i).input_value() for i in range(nums.count())][:3], ['1', '0', '0'])  # never an empty number box
                page.locator('.wf-type', has_text='TCP port').tap()
                page.locator('#wfPClose').tap()

                # » (or "+ Steps") opens the list over the canvas; picking a step goes back to the rail.
                page.locator('#wfPCollapse').tap()
                pal = page.locator('#wfPalette').bounding_box()
                self.assertGreaterEqual(pal['width'], 220)
                page.locator('#wfPList .wf-pitem[data-type=wait]').tap()
                self.assertLess(page.locator('#wfPalette').bounding_box()['width'], 80)
                w = node('Wait').bounding_box()
                panel = page.locator('#wfPanel').bounding_box()
                self.assertLess(w['x'] + w['width'], panel['x'], 'new step hidden under the settings')
                self.assertGreater(w['x'], 0)
                page.locator('#wfPClose').tap()

                # Finger drag: move a step, connect from a dot (a large target), quick menu
                # without popping up the keyboard.
                t = node('When checked').bounding_box()
                drag(t['x'] + 60, t['y'] + 30, t['x'] + 60, t['y'] + 110)
                self.assertGreater(node('When checked').bounding_box()['y'], t['y'] + 60)
                before = wires()
                port = node('When checked').locator('.wf-port.out').nth(1).bounding_box()
                drag(port['x'] + port['width'] / 2 + 8, port['y'] + port['height'] / 2 + 8, port['x'] + 150, port['y'] + 180)  # 8 px off the dot
                page.locator('#wfQuick').wait_for()
                self.assertFalse(page.evaluate("document.activeElement && document.activeElement.closest('#wfQuick') !== null"))
                page.locator('#wfQuick input').fill('resta')
                page.locator('#wfQuick .wf-pitem[data-type=restart]').tap()
                self.assertEqual(wires(), before + 1)
                page.locator('#wfPClose').tap()

                # Tap a wire, tap × to remove it; undo brings it back, redo removes it again.
                page.locator('#wfFit').tap()
                n = wires()
                hit = page.locator('#wfWires path.hit').first
                mid = page.evaluate("""() => { for (const p of document.querySelectorAll('#wfWires path.hit')) { const l = p.getTotalLength();
                    for (const f of [.5, .4, .6, .3, .7]) { const pt = p.getPointAtLength(l*f), m = p.getScreenCTM(), x = pt.x*m.a+m.e, y = pt.y*m.d+m.f;
                      if (document.elementFromPoint(x, y) === p) return [x, y]; } } return null; }""")
                self.assertIsNotNone(mid, 'no wire can be tapped')
                page.touchscreen.tap(mid[0], mid[1])
                page.wait_for_timeout(400)
                self.assertEqual(wires(), n)  # selecting never deletes
                page.locator('.wf-delwire').tap()
                self.assertEqual(wires(), n - 1)
                page.locator('#wfUndo').tap()
                self.assertEqual(wires(), n)
                page.locator('#wfRedo').tap()
                self.assertEqual(wires(), n - 1)
                for _ in range(10):
                    if page.locator('#wfUndo').is_disabled():
                        break
                    page.locator('#wfUndo').tap()
                self.assertEqual(page.locator('.wf-node').count(), 3)
                self.assertEqual(page.locator('#wfMsg').inner_text(), '')  # back to the start: nothing unsaved
                if os.environ.get('VALKYRIE_WD_SCREENSHOT'):
                    page.screenshot(path=os.environ['VALKYRIE_WD_SCREENSHOT'].replace('.png', '-tablet.png'))
                self.assertEqual(errors, [])
            finally:
                browser.close()
