"""Optional real-browser check of the Apps refresh button.

    VALKYRIE_TEST_BROWSER=1 python -m unittest test_apps_refresh_browser
"""
import os
import re
import unittest
from pathlib import Path

BASE = Path(__file__).parent


class AppsRefreshBrowserTests(unittest.TestCase):
    @unittest.skipUnless(os.environ.get("VALKYRIE_TEST_BROWSER") == "1", "opt-in Chromium test")
    def test_refresh_button_looks_for_apps(self):
        try:
            from playwright.sync_api import sync_playwright
        except ImportError:
            self.skipTest('Playwright not installed')
        source = (BASE/'templates'/'index.html').read_text()
        css = re.search(r'<style>(.*?)</style>', source, re.S).group(1)
        button = re.search(r'<button id="refresh".*?</button>', source, re.S).group(0)
        code = source[source.index("$('refresh').addEventListener"):source.index("const secureHost=")]
        page_html = f'''<!doctype html><meta charset="utf-8"><style>{css}</style><p id="error"></p><div class="toolbar">{button}</div>
          <script>const $=id=>document.getElementById(id);let fetching=false,editable=true,log=[],reply={{status:200,body:{{ok:true,finished:true}}}},delay=300;
          async function update(){{log.push('update');$('error').textContent='';}}
          async function authFetch(path,o){{log.push((o?.method||'GET')+' '+path);await new Promise(r=>setTimeout(r,delay));
            if(reply==='down')throw Error('network');return {{ok:reply.status<400,status:reply.status,json:async()=>reply.body}};}}
          {code}</script>'''
        rescan = 'POST api/v1/apps/rescan'
        with sync_playwright() as p:
            browser = p.chromium.launch(executable_path=os.environ.get('CHROMIUM') or None)
            page = browser.new_page()
            page.set_content(page_html)

            def click():
                page.evaluate('log=[]')
                page.click('#refresh')
                page.wait_for_function("!$('refresh').disabled")
                return page.evaluate('log'), page.inner_text('#error')
            page.evaluate("log=[];$('refresh').click();$('refresh').click()")  # a double click scans once
            self.assertTrue(page.evaluate("$('refresh').disabled&&$('refresh').classList.contains('busy')"))
            page.wait_for_function("!$('refresh').disabled")
            self.assertEqual(page.evaluate('log'), [rescan, 'update'])
            self.assertEqual(click(), ([rescan, 'update'], ''))
            page.evaluate("reply={status:200,body:{ok:true,finished:false}}")
            self.assertIn('Still looking', click()[1])
            page.evaluate("reply={status:503,body:{}}")
            self.assertIn('503', click()[1])
            page.evaluate("reply='down'")
            self.assertIn('Check the connection', click()[1])
            page.evaluate("editable=false")  # before the secure dashboard is set up: only shows the last scan
            self.assertEqual(click()[0], ['update'])
            browser.close()
