"""Optional real-browser check: the sidebar stays in place while the page scrolls.

    VALKYRIE_TEST_BROWSER=1 python -m unittest test_sidebar_browser
"""
import os
import re
import unittest
from pathlib import Path

BASE = Path(__file__).parent


class SidebarBrowserTests(unittest.TestCase):
    @unittest.skipUnless(os.environ.get("VALKYRIE_TEST_BROWSER") == "1", "opt-in Chromium test")
    def test_sidebar_stays_in_place(self):
        try:
            from playwright.sync_api import sync_playwright
        except ImportError:
            self.skipTest('Playwright not installed')
        source = (BASE/'templates'/'index.html').read_text()
        css = re.search(r'<style>(.*?)</style>', source, re.S).group(1)
        aside = re.search(r'<aside id="sidebar">.*?</aside>', source, re.S).group(0)
        tabs = source[source.index('function showCurrentTab(){'):source.index("window.addEventListener('resize',showCurrentTab)")]
        page_html = f'''<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><style>{css}</style></head>
          <body><div class="hostbar"></div>{aside}<main><div id="tall" style="height:3000px">Page</div></main>
          <script>const $=id=>document.getElementById(id);{tabs}</script></body></html>'''
        box = "()=>{const r=document.querySelector('#sidebar').getBoundingClientRect();return [r.top,r.bottom,innerHeight,scrollY]}"
        with sync_playwright() as p:
            # VALKYRIE_TEST_ENGINE=firefox or webkit checks the other browsers (Safari is WebKit).
            browser = getattr(p, os.environ.get('VALKYRIE_TEST_ENGINE', 'chromium')).launch(executable_path=os.environ.get('CHROMIUM') or None)
            page = browser.new_page(viewport={'width': 1300, 'height': 800})
            page.set_content(page_html)

            def scrolled(y):
                page.evaluate('y=>scrollTo(0,y)', y)
                return page.evaluate(box)
            for classes in ('', 'sidebar-collapsed'):
                page.evaluate('c=>{document.documentElement.className=c}', classes)
                for y in (0, 700, 99999):
                    top, bottom, height, at = scrolled(y)
                    self.assertEqual((top, bottom), (40, height), (classes, y))
                self.assertGreater(at, 2000)
                self.assertTrue(page.evaluate("()=>{const r=document.querySelector('#homeTab').getBoundingClientRect();return r.top>=40&&r.bottom<innerHeight}"))
            # The terminal dock: the sidebar ends above it.
            page.evaluate("()=>{document.documentElement.className='terminal-open'}")
            for y in (0, 99999):
                top, bottom, height, _ = scrolled(y)
                dock = page.evaluate("()=>parseFloat(getComputedStyle(document.body).paddingBottom)")
                self.assertGreater(dock, 200)
                self.assertEqual(top, 40)
                self.assertAlmostEqual(bottom, height - dock, delta=1)
            # A low window: the last entry is reached by scrolling the sidebar itself.
            page.evaluate("()=>{document.documentElement.className=''}")
            page.set_viewport_size({'width': 1300, 'height': 260})
            scrolled(500)
            page.evaluate("()=>{const s=document.querySelector('#sidebar');s.scrollTop=s.scrollHeight}")
            self.assertTrue(page.evaluate("()=>document.querySelector('#updTab').getBoundingClientRect().bottom<=innerHeight"))
            self.assertEqual(page.evaluate(box)[3], 500)
            # A short page gets no scrollbar because of the sidebar.
            page.set_viewport_size({'width': 1300, 'height': 800})
            page.evaluate("()=>{document.querySelector('#tall').style.height='50px'}")
            self.assertEqual(page.evaluate('()=>document.documentElement.scrollHeight-innerHeight'), 0)
            # Files: a full-window workspace.
            page.evaluate("()=>{document.documentElement.className='files-mode'}")
            self.assertEqual(page.evaluate(box)[:2], [40, 800])
            # Phones and narrow tablets: one row below the host bar that stays in place, with the
            # open page's entry in view, whether labels are shown or not.
            page.evaluate("()=>{document.querySelector('#tall').style.height='3000px'}")
            for width, height in ((320, 568), (390, 780), (768, 1024), (844, 390), (880, 800)):
                page.set_viewport_size({'width': width, 'height': height})
                for classes in ('', 'sidebar-collapsed'):
                    page.evaluate('c=>{document.documentElement.className=c}', classes)
                    for tab in ('homeTab', 'ctTab', 'updTab'):
                        page.evaluate("t=>{document.querySelectorAll('nav a').forEach(a=>a.removeAttribute('aria-current'));$(t).setAttribute('aria-current','page');showCurrentTab();}", tab)
                        for y in (0, 900, 99999):
                            top, bottom, _, at = scrolled(y)
                            self.assertEqual(top, 40, (width, classes, y))
                            self.assertLessEqual(bottom - top, 60)
                        self.assertGreater(at, 1500)
                        left, right = page.evaluate("t=>{const n=$('sidebarNav').getBoundingClientRect(),r=$(t).getBoundingClientRect();return [r.left-n.left,n.right-r.right]}", tab)
                        self.assertGreaterEqual(min(left, right), -1, (width, classes, tab))
                    self.assertEqual(page.evaluate('()=>document.documentElement.scrollWidth-innerWidth'), 0)
            browser.close()


if __name__ == '__main__':
    unittest.main()
