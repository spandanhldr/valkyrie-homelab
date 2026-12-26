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
  vms:[{name:'win11',state:'running'}],services:['nginx','samba'],disks:[{name:'nvme0n1',label:'690 NEO Pro'}],mounts:['/','/media/usb','/mnt/disk-nvme0n1p1'],admin:'bubun',kinds:[]};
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
  if(path.endsWith('watchdog/test')){const b=JSON.parse(opts.body);if(b.password!=='admin')return new Response('{"error":"Wrong password."}',{status:403});return ok(b.node?{ok:true,detail:'Notification: test sent'}:{ok:false,detail:'Connection refused',ms:0});}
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
    return '<!doctype html><meta charset="utf-8"><style>'+css+'body{display:block;padding:18px}</style>'+STUB+view+'<script>watchdogView.open()</script>'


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
                page = browser.new_page(viewport={'width': 1400, 'height': 900})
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
                page.locator('#wfPFoot button', has_text='Test this step').click()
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
                page.locator('#wfWires path.hit').first.dispatch_event('pointerdown')
                page.locator('.wf-delwire').click()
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
                # Run now, after a confirmation.
                page.locator('#wfRunBtn').click()
                page.locator('#wfRunMenu button[data-branch=down]').click()
                page.get_by_text('Running the failure branch', exact=False).wait_for()
                self.assertEqual(sent()[-1]['body'], {'id': 'nextcloud-web', 'branch': 'down', 'password': 'admin'})
                self.assertTrue(any('failure branch' in d for d in dialogs))

                # Back on the list: tags describe the workflow; pausing keeps the secrets.
                page.locator('#wfBack').click()
                page.locator('.wd-row').wait_for()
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
