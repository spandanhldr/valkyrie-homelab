"""Optional browser regression for the Watchdog page using fixture responses, no live hardware.
Run: VALKYRIE_TEST_BROWSER=1 VALKYRIE_TEST_CHROMIUM=/usr/bin/chromium python -m unittest test_watchdog_browser
"""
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
function item(m){const c={...m.check};delete c.secret;const w={kind:m.webhook.kind};
  return {...m,check:c,webhook:w,summary:m.check.kind.toUpperCase()+' summary',state:m.enabled?'down':'paused',detail:'Connection refused',action:'',checked:Math.floor(Date.now()/1000)-30,
    since:Math.floor(Date.now()/1000)-600,has_secret:!!m.check.secret,has_webhook:!!m.webhook.url,webhook_host:'ntfy.sh',uptime_24h:0.9731,uptime_7d:0.99,avg_ms:42.5,
    bar:Array.from({length:48},(_,i)=>i<5?-1:i%9===0?0:i%7===0?0.5:1),mount_path:m.check.mount?'/mnt/valkyrie-network/'+m.id:'',mounted:!!m.check.mount};}
window.authFetch=async (path,opts={})=>{
  const ok=o=>new Response(JSON.stringify(o));
  if(path.endsWith('watchdog/targets'))return ok(targets);
  if(path.includes('watchdog/history')){const now=Math.floor(Date.now()/1000);return ok({step:300,uptime:0.97,avg_ms:40,
     points:Array.from({length:288},(_,i)=>({t:now-86400+i*300,n:i<20?0:5,up:i%40===0?0:i%33===0?0.6:1,avg_ms:i<20?0:30+(i%17),max_ms:60})),
     events:[{at:now-600,id:'web',name:'Web',type:'down',text:'Connection refused'},{at:now-500,id:'web',name:'Web',type:'action',text:'Restarted container nextcloud'}]});}
  if(opts.body)sent.push({path,body:JSON.parse(opts.body)});
  if(path.endsWith('watchdog/test')){const b=JSON.parse(opts.body);return ok(b.webhook?{ok:true,detail:'Test message sent'}:{ok:false,detail:'Connection refused',ms:0});}
  if(path.endsWith('watchdog/save')){const b=JSON.parse(opts.body);if(b.password!=='admin')return new Response('{"error":"Wrong password."}',{status:403});
     const m=item(b.monitor);saved=saved.filter(x=>x.id!==m.id);saved.push(m);return ok({ok:true});}
  if(path.endsWith('watchdog'))return ok({monitors:saved,events:[],counts:{up:0,down:saved.filter(m=>m.enabled).length,paused:saved.filter(m=>!m.enabled).length,pending:0},
     kinds:['http','tcp','ping','dns','container','vm','service','disk_space','smart','mount','smb','command']});
  return ok({ok:true});
};
</script>'''


@unittest.skipUnless(os.environ.get('VALKYRIE_TEST_BROWSER') == '1', 'opt-in Chromium test')
class WatchdogBrowserTests(unittest.TestCase):
    def test_editor_list_detail_and_actions(self):
        try:
            from playwright.sync_api import sync_playwright
        except ImportError:
            self.skipTest('Playwright not installed')
        css = re.search(r'<style>(.*?)</style>', (BASE/'templates/index.html').read_text(), re.S).group(1)
        view = (BASE/'templates/views/watchdog.html').read_text().replace('id="wdView" hidden', 'id="wdView"')
        fixture = '<!doctype html><meta charset="utf-8"><style>'+css+'body{display:block;padding:18px}</style>'+STUB+view+'<script>watchdogView.open()</script>'
        with sync_playwright() as p:
            executable = Path(os.environ.get('VALKYRIE_TEST_CHROMIUM', p.chromium.executable_path))
            if not executable.is_file():
                self.skipTest('Chromium unavailable')
            browser = p.chromium.launch(headless=True, executable_path=str(executable), args=['--no-sandbox'])
            try:
                page = browser.new_page(viewport={'width': 1280, 'height': 900})
                errors = []
                page.on('pageerror', lambda e: errors.append(str(e)))
                page.set_content(fixture)
                page.get_by_text('No monitors yet', exact=False).wait_for()
                sent = lambda: page.evaluate('sent')

                # A website monitor that restarts a container and keeps a project stopped.
                page.locator('#wdNew').click()
                page.locator('#wdContainer option[value="nextcloud"]').wait_for(state='attached')
                self.assertTrue(page.locator('#wdURL').is_hidden(), 'fields shown before a type is chosen')
                for kind in ('Network', 'Valkyrie', 'Storage', 'Custom'):
                    page.locator('.wd-tgroup > span', has_text=kind).wait_for()
                page.locator('.wd-type[data-kind=http]').click()
                self.assertTrue(page.locator('.wd-type[data-kind=tcp]').is_hidden())
                page.locator('#wdURL').fill('https://cloud.local/status.php')
                page.locator('#wdKeyword').fill('installed')
                page.locator('#wdName').fill('Nextcloud Web')
                self.assertEqual(page.locator('#wdId').input_value(), 'nextcloud-web')
                page.locator('#wdGroup').fill('Apps')
                page.locator('#wdHookKind').select_option('ntfy')
                page.locator('#wdHookURL').fill('https://ntfy.sh/valkyrie-x')
                page.locator('#wdRestartPick').select_option('["container","nextcloud",""]')
                page.locator('#wdRestartAdd').click()
                page.locator('#wdGuardPick').select_option('["project","jellyfin","disk:ssd"]')
                page.locator('#wdGuardAdd').click()
                self.assertEqual(page.locator('#wdGuardPick option[value*=service]').count(), 0, 'services offered as guards')
                # Test needs the password; a failing test shows why.
                page.locator('#wdTest').click()
                page.get_by_text('Enter your administrator password', exact=False).first.wait_for()
                page.locator('#wdPassword').fill('admin')
                page.locator('#wdTest').click()
                page.get_by_text('Down · Connection refused', exact=False).wait_for()
                page.locator('#wdHookTest').click()
                page.get_by_text('Test message sent', exact=False).wait_for()
                # Interval below the timeout pulls the timeout down.
                page.locator('#wdInterval').fill('10')
                page.locator('#wdInterval').dispatch_event('change')
                self.assertEqual(page.locator('#wdTimeout').input_value(), '9')
                page.locator('#wdSave').click()
                page.locator('#wdList .wd-row').wait_for()
                body = sent()[-1]['body']
                self.assertEqual(body['old'], '')
                m = body['monitor']
                self.assertEqual(m['check'], {'kind': 'http', 'url': 'https://cloud.local/status.php', 'method': 'GET', 'status': '200-399',
                                              'keyword': 'installed', 'follow': False, 'insecure': False, 'max_ms': 0})
                self.assertEqual(m['restart'], [{'kind': 'container', 'name': 'nextcloud'}])
                self.assertEqual(m['guard'], [{'kind': 'project', 'name': 'jellyfin', 'storage': 'disk:ssd'}])
                self.assertEqual(m['webhook'], {'kind': 'ntfy', 'url': 'https://ntfy.sh/valkyrie-x'})
                self.assertEqual((m['interval'], m['timeout'], m['group']), (10, 9, 'Apps'))
                self.assertFalse(page.locator('#wdEditor').evaluate('d=>d.open'))
                self.assertEqual(page.locator('#wdPassword').input_value(), '')
                page.get_by_text('97.3%').wait_for()
                self.assertEqual(page.locator('.wd-row .wd-bar i').count(), 48)
                page.locator('.wd-group', has_text='Apps').wait_for()

                # An SMB share mounted for apps; wrong password keeps the editor open.
                page.locator('#wdNew').click()
                page.locator('.wd-type[data-kind=smb]').click()
                self.assertTrue(page.locator('#wdUID').is_hidden())
                page.locator('#wdMount').check()
                self.assertTrue(page.locator('#wdUID').is_visible())
                page.locator('#wdName').fill('Windows media')
                for sel, val in (('#wdSmbHost', 'windows.local'), ('#wdShare', 'Media'), ('#wdUser', 'reader'), ('#wdSecret', 'pw')):
                    page.locator(sel).fill(val)
                self.assertIn('/mnt/valkyrie-network/windows-media', page.locator('#wdMountPath').text_content())
                page.locator('#wdPassword').fill('wrong')
                page.locator('#wdSave').click()
                page.get_by_text('Wrong password.').wait_for()
                self.assertTrue(page.locator('#wdEditor').evaluate('d=>d.open'))
                page.locator('#wdPassword').fill('admin')
                page.locator('#wdSave').click()
                page.locator('.wd-row', has_text='Windows media').wait_for()
                self.assertEqual(sent()[-1]['body']['monitor']['check']['secret'], 'pw')

                # Editing never shows saved secrets; the ID is fixed.
                page.locator('.wd-row', has_text='Windows media').get_by_role('button', name='Edit').click()
                page.locator('#wdSecret').wait_for()
                self.assertEqual(page.locator('#wdSecret').input_value(), '')
                self.assertIn('Leave blank', page.locator('#wdSecret').get_attribute('placeholder'))
                self.assertTrue(page.locator('#wdId').evaluate('e=>e.readOnly'))
                self.assertTrue(page.locator('#wdMount').is_checked())
                page.locator('#wdCancel').click()

                # Detail: chart, events, pause sends the monitor without secrets.
                page.locator('.wd-row', has_text='Nextcloud Web').click()
                page.locator('#wdChart rect').first.wait_for(state='attached')
                self.assertEqual(page.locator('#wdChart rect').count(), 288)
                page.locator('#wdDEvents', has_text='Restarted container nextcloud').wait_for()
                page.locator('#wdDetail .wd-seg button[data-range="7d"]').click()
                page.get_by_text('One bar per hour').wait_for()
                page.locator('#wdDActs').get_by_role('button', name='Pause').click()
                self.assertEqual(page.locator('#wdCPassword').get_attribute('type'), 'password')
                page.get_by_text('stays stopped while it is paused', exact=False).wait_for()
                page.locator('#wdCPassword').fill('admin')
                page.locator('#wdCGo').click()
                page.locator('#wdDActs').get_by_role('button', name='Resume').wait_for()
                body = sent()[-1]['body']
                self.assertEqual((body['old'], body['monitor']['enabled'], body['monitor']['webhook']), ('nextcloud-web', False, {'kind': 'ntfy', 'url': ''}))
                self.assertNotIn('summary', body['monitor'])
                page.locator('#wdDClose').click()

                # Filters and search.
                page.locator('.wd-stat', has_text='Paused').click()
                self.assertEqual(page.locator('.wd-row').count(), 1)
                page.locator('.wd-stat', has_text='Paused').click()
                page.locator('#wdSearch').fill('windows')
                self.assertEqual(page.locator('.wd-row').count(), 1)
                page.locator('#wdSearch').fill('')
                page.locator('#wdSearch').dispatch_event('input')

                page.set_viewport_size({'width': 390, 'height': 850})
                self.assertTrue(page.evaluate('document.documentElement.scrollWidth <= innerWidth+1'))
                page.locator('#wdNew').click()
                page.locator('.wd-type[data-kind=disk_space]').click()
                self.assertTrue(page.evaluate('document.getElementById("wdEditor").scrollWidth <= document.getElementById("wdEditor").clientWidth+1'))
                if os.environ.get('VALKYRIE_WD_SCREENSHOT'):
                    page.screenshot(path=os.environ['VALKYRIE_WD_SCREENSHOT'])
                self.assertEqual(errors, [])
            finally:
                browser.close()
