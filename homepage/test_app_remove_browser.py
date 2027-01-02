"""Optional real-browser check of Remove in the app card editor.

    VALKYRIE_TEST_BROWSER=1 python -m unittest test_app_remove_browser
"""
import os
import re
import unittest
from pathlib import Path

BASE = Path(__file__).parent


class AppRemoveBrowserTests(unittest.TestCase):
    @unittest.skipUnless(os.environ.get("VALKYRIE_TEST_BROWSER") == "1", "opt-in Chromium test")
    def test_remove_only_for_apps_that_are_gone(self):
        try:
            from playwright.sync_api import sync_playwright
        except ImportError:
            self.skipTest('Playwright not installed')
        source = (BASE/'templates'/'index.html').read_text()
        css = re.search(r'<style>(.*?)</style>', source, re.S).group(1)
        dialog = re.search(r'<dialog class="ed" id="appDialog".*?</dialog>', source, re.S).group(0)
        code = source[source.index('function openEditor(x){'):source.index('// ------------------------------------------------- dashboard settings')]
        code += source[source.index('/* Remove the card of an app'):source.index('async function saveApp(body){')]
        page_html = f'''<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><style>{css}</style>{dialog}
          <script>const $=id=>document.getElementById(id);let items=[],logos={{}},ed={{}},log=[],reply={{status:200,body:{{ok:true}}}};
          const edMode=()=>{{}},edPreview=()=>{{}};async function update(){{log.push('update');}}
          async function authFetch(path,o){{log.push([o.method,path,o.body]);if(reply==='down')throw Error('No connection.');return {{ok:reply.status<400,status:reply.status,json:async()=>reply.body}};}}
          const app=more=>({{key:'vm:win-server.7101',name:'Old app',detected_name:'Old app',category:'VMs',kind:'vm',status:'offline',source:'discovered',
            port:7101,scheme:'http',path:'/',icon_mode:'auto',edited:true,ports:[{{port:7101,scheme:'http',status:'offline'}}],...more}});
          {code}</script>'''
        with sync_playwright() as p:
            browser = p.chromium.launch(executable_path=os.environ.get('CHROMIUM') or None)
            page = browser.new_page(viewport={'width': 1100, 'height': 900})
            page.set_content(page_html)
            asked, answer = [], [True]
            page.on('dialog', lambda d: (asked.append(d.message), d.accept() if answer[0] else d.dismiss()))

            def shown(more):
                page.evaluate("m=>{$('appDialog').close();openEditor(app(m));}", more)
                return page.is_visible('#edRemove')
            self.assertFalse(shown({'status': 'online'}))
            self.assertFalse(shown({'status': 'unverified'}))
            self.assertFalse(shown({'source': 'configured'}))
            self.assertTrue(shown({}))
            if os.environ.get('SHOT'):
                page.screenshot(path=os.environ['SHOT'])
            answer[0] = False  # Cancel: nothing is sent
            page.click('#edRemove')
            self.assertEqual(page.evaluate('log'), [])
            self.assertIn('Old app', asked[0])
            self.assertIn('Nothing on the VM is deleted', asked[0])
            answer[0] = True
            for reply, text in (("{status:400,body:{error:'This app is running.'}}", 'This app is running.'), ("{status:404,body:{}}", 'Update Core'),
                                ("{status:500,body:{}}", '500'), ("'down'", 'No connection')):
                page.evaluate('reply=' + reply)
                page.click('#edRemove')
                page.wait_for_function("!$('edRemove').disabled")
                self.assertIn(text, page.inner_text('#edErr'))
                self.assertTrue(page.evaluate("$('appDialog').open&&!$('edSave').disabled"))
            page.evaluate("log=[];reply={status:200,body:{ok:true}}")
            page.click('#edRemove')
            page.wait_for_function("!$('appDialog').open")
            self.assertEqual(page.evaluate('log'), [['POST', 'api/v1/apps/remove', '{"key":"vm:win-server.7101"}'], 'update'])
            page.set_viewport_size({'width': 390, 'height': 800})
            self.assertTrue(shown({}))
            self.assertLessEqual(page.evaluate("$('appDialog').scrollWidth-$('appDialog').clientWidth"), 0)
            if os.environ.get('SHOT'):
                page.screenshot(path=os.environ['SHOT'].replace('.png', '-phone.png'))
            browser.close()


if __name__ == '__main__':
    unittest.main()
