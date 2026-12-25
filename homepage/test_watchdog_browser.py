"""Optional browser regression using fixture responses, no live hardware.
Run: VALKYRIE_TEST_BROWSER=1 VALKYRIE_TEST_CHROMIUM=/usr/bin/chromium python -m unittest test_watchdog_browser
"""
import os
import re
import unittest
from pathlib import Path

BASE = Path(__file__).parent


@unittest.skipUnless(os.environ.get('VALKYRIE_TEST_BROWSER') == '1', 'opt-in Chromium test')
class WatchdogBrowserTests(unittest.TestCase):
    def test_form_and_controls(self):
        try:
            from playwright.sync_api import sync_playwright
        except ImportError:
            self.skipTest('Playwright not installed')
        css = re.search(r'<style>(.*?)</style>', (BASE/'templates/index.html').read_text(), re.S).group(1)
        view = (BASE/'templates/views/watchdog.html').read_text().replace('id="wdView" hidden', 'id="wdView"')
        stub = '''<script>
        window.sent=[];
        let saved=[];
        window.authFetch=async (path,opts={})=>{
          if(path.endsWith('compose/projects'))return new Response(JSON.stringify({projects:[{name:'jellyfin',storage:'disk:ssd',label:'SSD'}]}));
          if(path.endsWith('watchdog/save')){let b=JSON.parse(opts.body);sent.push(b);let r={...b.rule,secret:undefined,has_secret:true,state:'healthy',detail:'Dependency available',action:'Project running',checked:1,mounted:true,mount_path:'/mnt/valkyrie-network/'+b.rule.id};saved=[r];return new Response('{"ok":true}');}
          if(path.endsWith('watchdog'))return new Response(JSON.stringify({rules:saved,events:[]}));
          return new Response('{"ok":true}');
        };
        </script>'''
        fixture = '<!doctype html><meta charset="utf-8"><style>'+css+'body{display:block;padding:18px}</style>'+stub+view+'<script>watchdogView.open()</script>'
        with sync_playwright() as p:
            executable=Path(os.environ.get('VALKYRIE_TEST_CHROMIUM', p.chromium.executable_path))
            if not executable.is_file(): self.skipTest('Chromium unavailable')
            browser=p.chromium.launch(headless=True,executable_path=str(executable),args=['--no-sandbox'])
            try:
                page=browser.new_page(viewport={'width':1240,'height':900});errors=[];page.on('pageerror',lambda e:errors.append(str(e)));page.set_content(fixture)
                page.get_by_role('button',name='New watchdog').click();page.locator('#wdSave').wait_for();page.locator('#wdName').fill('Windows media');page.locator('#wdId').fill('media');page.locator('#wdHost').fill('192.168.1.50');page.locator('#wdShare').fill('Media');page.locator('#wdUser').fill('reader');page.locator('#wdSecret').fill('test-password');page.locator('#wdTarget').select_option('["jellyfin","disk:ssd"]');page.locator('#wdPassword').fill('admin-password');page.locator('#wdSave').click();page.get_by_text('Project running',exact=False).wait_for()
                self.assertEqual(page.evaluate('sent[0].rule.project'),'jellyfin');self.assertEqual(page.evaluate('sent[0].rule.read_only'),True)
                page.get_by_role('button',name='Edit',exact=True).click();self.assertEqual(page.locator('#wdSecret').input_value(),'');self.assertTrue(page.locator('#wdId').evaluate('(e)=>e.readOnly'));page.locator('#wdCancel').click()
                page.get_by_role('button',name='Pause',exact=True).click();self.assertEqual(page.locator('#wdDialogPassword').get_attribute('type'),'password');page.locator('#wdDialogPassword').fill('admin-password');page.locator('#wdDialogGo').click();page.get_by_role('button',name='Resume',exact=True).wait_for();self.assertFalse(page.evaluate('sent[1].rule.enabled'))
                page.get_by_role('button',name='New watchdog').click();page.locator('#wdKind').select_option('tcp');self.assertFalse(page.locator('#wdShare').is_visible());self.assertTrue(page.locator('#wdPort').is_visible())
                page.set_viewport_size({'width':390,'height':850});self.assertTrue(page.evaluate('document.documentElement.scrollWidth <= innerWidth+1'));self.assertEqual(errors,[])
                if os.environ.get('VALKYRIE_WD_SCREENSHOT'): page.screenshot(path=os.environ['VALKYRIE_WD_SCREENSHOT'],full_page=True)
            finally: browser.close()
