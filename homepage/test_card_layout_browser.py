"""Optional real-browser regression for card overflow.

Run with a development environment containing Playwright and Chromium:
    VALKYRIE_TEST_BROWSER=1 python -m unittest test_card_layout_browser
There is no Playwright dependency on the installed server.
"""
import os
import re
import unittest
from pathlib import Path

BASE = Path(__file__).parent


class CardLayoutBrowserTests(unittest.TestCase):
    @unittest.skipUnless(os.environ.get("VALKYRIE_TEST_BROWSER")=="1", "opt-in Chromium layout test")
    def test_workload_cards_at_narrow_and_wide_widths(self):
        try:
            from playwright.sync_api import sync_playwright
        except ImportError:
            self.skipTest('Playwright not installed')

        source = (BASE/'templates'/'index.html').read_text()
        css = re.search(r'<style>(.*?)</style>', source, re.S).group(1)
        render = source[source.index('function renderVms(info)'):
                        source.index("$('ctMore').onclick")]
        # Populate the original renderers with synthetic containers/VMs/shares,
        # including the names in the reported issue. No API or host access.
        fixture = f'''<!doctype html><meta charset="utf-8"><style>{css}
          body{{display:block;padding:0;margin:0}} .wgrid{{margin:8px}}
          </style>
          <section id="ctPanel"><span id="ctCount"></span><div id="ctGrid" class="wgrid"></div>
            <p id="ctNote"></p><button id="ctMore"></button></section>
          <section id="vmPanel"><span id="vmCount"></span><div id="vmGrid" class="wgrid"></div></section>
          <section id="shPanel"><span id="shCount"></span><div id="shGrid" class="wgrid"></div></section>
          <script>
          const $=id=>document.getElementById(id);
          function element(tag,cls,text){{
            const e=document.createElement(tag);if(cls)e.className=cls;
            if(text!==undefined)e.textContent=text;return e;
          }}
          const bytes=x=>x?Math.round(x/1048576)+' MB':'0 B';
          const duration=()=> 'Up 2 minutes';
          {render}
          renderContainers({{available:true,containers:[
            {{name:'pyspark-spark-master-1',state:'running',status:'Up 2 minutes',
              cpu:0.5,mem:281018368,mem_limit:1073741824,
              image:'spark:4.0.3-java21-python3',project:'pyspark',
              ports:[{{proto:'tcp',host:7077,guest:7077}},{{proto:'tcp',host:9953,guest:9953}}]}},
            {{name:'pyspark-spark-worker-1',state:'running',status:'Up 2 minutes',
              cpu:0.3,mem:247463936,mem_limit:1073741824,
              image:'spark:4.0.3-java21-python3',project:'pyspark',ports:[]}},
            {{name:'pysparkairflowverylongunbrokencontainername',state:'running',status:'Up 2 minutes (unhealthy)',
              cpu:100,mem:107374182400,mem_limit:107374182400,
              image:'spark:4.0.3-java21-python3',
              project:'pysparkverylongunbrokenprojectnameforstresschecking',ports:[]}}
          ]}});
          renderVms({{fresh:true,vms:[{{name:'extremely-long-virtual-machine-name',
            state:'running',cpu:10,cpus:2,rss:1073741824,memory:2048,network:{{mode:'bridge'}}}}]}});
          renderShares({{running:true,shares:[{{name:'extremelylongsharedfoldername',
            path:'/mnt/storage/long/folder',clients:1024,users:1024,guest:true}}]}});
          </script>'''
        with sync_playwright() as p:
            executable = Path(p.chromium.executable_path)
            if not executable.is_file():
                # A custom local Chromium binary can be used for developer/CI runs.
                override = os.environ.get('VALKYRIE_TEST_CHROMIUM')
                if not override or not Path(override).is_file():
                    self.skipTest('Chromium browser binary unavailable')
                executable = Path(override)
            browser = p.chromium.launch(headless=True, executable_path=str(executable))
            try:
                page = browser.new_page(viewport={'width':1400,'height':1100})
                page.set_content(fixture)
                self.assertEqual(page.locator('.vmc').count(), 5)
                # Widths are card/panel widths rather than viewport widths, so
                # sidebar collapse and multi-panel layouts get the same coverage.
                for width in (200,220,248,280,360,700):
                    page.locator('.wgrid').evaluate_all(
                        '(grids,w)=>grids.forEach(g=>g.style.width=w+"px")',width)
                    problems=page.locator('.vmc').evaluate_all('''cards=>cards.flatMap(card=>{
                      const box=card.getBoundingClientRect();
                      const bad=[];
                      for(const e of card.querySelectorAll('.vmt,.vmn,.vms,.vmm,.vmtags,.vmtags span,.vmtags a')){
                        const r=e.getBoundingClientRect();
                        if(r.left<box.left-1||r.right>box.right+1||
                           (!e.classList.contains('shpath') && e.scrollWidth>e.clientWidth+1))
                          bad.push(e.className+': '+e.textContent);
                      }
                      // Each status dot and every rendered text line must be
                      // visible within the same card; the intentional share
                      // path ellipsis is covered by a tooltip/management view.
                      for(const e of card.querySelectorAll('.vmn,.vms')){
                        const range=document.createRange();range.selectNodeContents(e);
                        for(const r of range.getClientRects())
                          if(r.left<box.left-1||r.right>box.right+1)bad.push(e.textContent);
                      }
                      return bad;
                    })''')
                    self.assertEqual(problems,[],f'{width}px: {problems}')
                    if width <= 248:
                        self.assertTrue(page.locator('.vmt').evaluate_all('''heads=>heads.every(h=>{
                          const title=h.querySelector('.vmn').getBoundingClientRect();
                          const status=h.querySelector('.vms').getBoundingClientRect();
                          return status.top>=title.bottom-1;
                        })'''))
            finally:
                browser.close()
