import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path
import django

os.environ['DJANGO_SETTINGS_MODULE']='homepage.settings'
os.environ['VALKYRIE_HOSTNAME']='valkyrie'  # the test server's name (any name works)
django.setup()
from django.test import Client
from unittest.mock import patch

class HomepageTests(unittest.TestCase):
    def test_django_is_pages_only(self):
        c=Client(HTTP_HOST='valkyrie.local')
        self.assertContainsPage(c.get('/'))
        for path in ('/api/services/','/api/deployments/','/api/apps/','/api/logos/','/api/icons/'):
            self.assertEqual(c.get(path).status_code,404)
        # Only the gateway (loopback) may reach Django.
        self.assertEqual(c.get('/',REMOTE_ADDR='192.168.1.20').status_code,403)
        import homepage
        pkg=Path(homepage.__file__).parent
        for gone in ('discovery.py','metrics.py','apps.py','deployments.py','address.py'):
            self.assertFalse((pkg/gone).exists(),gone)
        self.assertNotIn('psutil',(Path(__file__).parent/'requirements.txt').read_text())

    def test_host_controls(self):
        c=Client(HTTP_HOST='valkyrie.local')
        with patch('homepage.views.socket.gethostname',return_value='valkyrie'):
            page=c.get('/').content
        for value in (b'VALKYRIE',b'id="terminalButton"',b'id="rebootButton"',b'id="poweroffButton"',b'id="powerDialog"',b"authFetch('api/v1/power'",b'id="accountButton"',b'action="/__valkyrie/logout"',b'X-Valkyrie-Proof'):
            self.assertIn(value,page)
        self.assertEqual(c.post('/power/reboot').status_code,404)

    def test_sidebar_navigation(self):
        c=Client(HTTP_HOST='valkyrie.local')
        page=c.get('/').content
        for item in (b'id="sidebarToggle"',b'aria-controls="sidebarNav"',
                     b'aria-expanded="true"',b'valkyrie.sidebar.collapsed',
                     b'id="sidebarNav"',b'aria-label="Overview"',
                     b'aria-label="Docker install"'):
            self.assertIn(item,page)
        # Releases are installed locally: no deployment log page, no GitHub links.
        for gone in (b'Deployment logs',b'id="logTab"',b'api/v1/deployments',b'github.com',b'#deployments'):
            self.assertNotIn(gone,page)

    def test_watchdog_page(self):
        page = Client(HTTP_HOST='valkyrie.local').get('/').content
        for item in (b'href="#watchdog"', b'id="wdView"', b'id="wfEditor"', b'id="wfCanvas"', b'id="wfPalette"', b'id="wdDetail"', b'id="wdCPassword"',
                     b'watchdog/save', b'watchdog/test', b'watchdog/history', b'watchdog/targets', b"window.watchdogView.open()"):
            self.assertIn(item, page)
        # Template placeholders reach the page untouched (not eaten by Django).
        self.assertIn(b"'{{name}} is {{STATE}}'", page)
        self.assertNotIn(b'{% verbatim', page)
        # Every step the agent runs is offered.
        steps = page.split(b'const NODES={', 1)[1].split(b'};', 1)[0]
        for t in (b'notify:', b'webhook:', b'http:', b'email:', b'command:', b'start:', b'stop:', b'restart:', b'guard:', b'wait:', b'if:', b'limit:', b'repeat:'):
            self.assertIn(t, steps)
        # Every check type the agent supports is offered.
        for kind in (b'http:', b'tcp:', b'ping:', b'dns:', b'container:', b'vm:', b'service:', b'disk_space:', b'smart:', b'mount:', b'smb:', b'command:'):
            self.assertIn(kind, page.split(b'const KINDS=', 1)[1].split(b'};', 1)[0])

    def test_sidebar_order_and_docker_mark(self):
        page = Client(HTTP_HOST='valkyrie.local').get('/').content
        sidebar = page.split(b'id="sidebarNav"', 1)[1].split(b'</nav>', 1)[0]
        order = (b'id="homeTab"', b'id="filesTab"', b'id="installTab"', b'id="ctTab"', b'id="vmTab"', b'id="diskTab"', b'id="updTab"')
        positions = [sidebar.index(item) for item in order]
        self.assertEqual(positions, sorted(positions))
        self.assertIn(b'class="docker-mark"', sidebar)
        self.assertIn(b'nav a svg.docker-mark{fill:currentColor;stroke:none}', page)
        self.assertNotIn(b'M12 3v12m-5-5 5 5 5-5', sidebar)

    def test_full_window_files_workspace(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        # The standalone action stays available in the host toolbar; the Files
        # view itself has no redundant heading or margin-producing wrapper.
        self.assertNotIn(b'filesDirect',page)
        self.assertIn(b"loadFrame('filesFrame','files'",page)
        self.assertIn(b"loadFrame('vmFrame','vms'",page)
        self.assertIn(b"authFetch('dashboard/'+page)",page)
        files=page.split(b'<section id="filesView"',1)[1].split(b'</section>',1)[0]
        self.assertIn(b'id="filesFrame"',files)
        self.assertNotIn(b'<header',files)
        self.assertIn(b"classList.toggle('files-mode',view==='files')",page)
        self.assertIn(b":root.files-mode main{",page)
        self.assertIn(b"max-width:none;padding:0;overflow:hidden",page)
        self.assertIn(b":root.files-mode #filesView iframe{flex:1 1 0;min-height:0",page)

    def test_integrated_admin_panels(self):
        c=Client(HTTP_HOST='valkyrie.local')
        page=c.get('/').content
        for item in (b'href="#docker"',b'id="dockerView"',b"authFetch('api/v1/compose/deploy'",b"authFetch('api/v1/compose/status')",
                     b'id="terminalPanel"',b'id="terminalScreen"',b'id="terminalClose"',b'/__valkyrie/api/v1/terminal?cols=',b'/__valkyrie/static/xterm/xterm.js',
                     b'id="terminalMinimize"',b'id="terminalExpand"',b'tmux',
                     b'secureDashboard'):
            self.assertIn(item,page)
        self.assertNotIn(b'id="terminalButton" href="https://',page)
        for old in (b':9444',b':9445',b':9446',b':9447',b'terminalFrame',b'adminOrigin'):
            self.assertNotIn(old,page)
        self.assertNotIn(b'dockerFrame',page)
        for path in ('/embedded','/install/ram/0/demo','/power/reboot'):
            self.assertEqual(c.post(path).status_code,404)

    def test_containers_lists_idle_projects(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        view=page.split(b'<section id="ctView"',1)[1].split(b'</script>',1)[0]
        for item in (b"api('compose/projects')", b"Saved projects \xc2\xb7 not started", b"function renderProject(pname)",
                     b"action:'start',password", b"projects.filter(p=>!list.some(c=>c.project===p.name))"):
            self.assertIn(item,view,item)

    def test_vm_manage_page(self):
        page=(Path(__file__).parent/'pages'/'vms.html').read_bytes()
        for item in (b"api('GET',`vms/${current}/hardware`)", b"api('POST',`vms/${current}/hardware`,hw)", b"api('POST',`vms/${current}/xml`,{xml:ta.value,password:pw.value})",
                     b"api('POST',`vms/${current}/firewall`,{firewall:fw,cards})", b"action:'revert'", b"api('POST',`vms/${cloneSrc.name}/clone`",
                     b"api('GET','vms/job')", b'IOMMU group', b'Add PCI device'):
            self.assertIn(item,page,item)
        # Values from the server are written with textContent (svg icons are fixed strings).
        script=page.split(b'<script>',1)[1]
        self.assertNotIn(b'innerHTML=v.',script)
        self.assertEqual(script.count(b'.innerHTML='),script.count(b'.innerHTML=svg(')+script.count(b".innerHTML=ic?svg(ic):''"))

    def test_vm_console_socket_is_opened_by_the_dashboard_page(self):
        # Firefox refuses a websocket started inside the srcdoc frame that holds this page.
        page=(Path(__file__).parent/'pages'/'vms.html').read_text()
        self.assertIn('new host.WebSocket(`wss://',page)
        self.assertIn("new RFB($('screen'),socket)",page)
        self.assertNotIn('new WebSocket(',page.replace('new host.WebSocket(',''))

    def test_iso_actions_use_one_aligned_button_group(self):
        page=(Path(__file__).parent/'pages'/'vms.html').read_text()
        self.assertIn('class="iso-actions" aria-label="Actions"',page)
        self.assertIn(".iso-buttons{display:flex;align-items:center;justify-content:flex-end;gap:6px;flex-wrap:nowrap}",page)
        self.assertIn(".iso-buttons button{height:32px;min-height:32px;",page)
        self.assertIn("const td=el('td','iso-actions'),buttons=el('div','iso-buttons');",page)
        self.assertIn("buttons.append(mv,b);td.append(buttons);",page)

    def test_vm_embedded_spacing_and_firmware_flags(self):
        dashboard=(Path(__file__).parent/'templates'/'index.html').read_text()
        vm=(Path(__file__).parent/'pages'/'vms.html').read_text()
        self.assertIn('#vmView{margin-right:calc(-1 * var(--page-gutter,24px))}',dashboard)
        self.assertIn('--page-gutter:16px',dashboard)
        self.assertIn('calc(var(--vm-gutter,24px) - (100vw - 100%))',vm)
        self.assertIn('host.getComputedStyle(main).paddingRight',vm)
        self.assertIn('.hw{display:grid;grid-template-columns:repeat(3,minmax(0,1fr))',vm)
        self.assertIn("const fwFlags=el('div','f firmware-flags');",vm)
        self.assertIn("fwFlags.append(chkIn(hw,'secure_boot','Secure Boot'),chkIn(hw,'tpm','TPM 2.0'),chkIn(hw,'boot_menu','Boot menu'));",vm)
        self.assertIn("sec('Firmware and machine',f3,fwFlags,f4",vm)

    def test_iso_upload_and_move_controls(self):
        page=(Path(__file__).parent/'pages'/'vms.html').read_text()
        self.assertIn('type="button" id="isoChoose"',page)
        self.assertIn('id="isoFile" accept=".iso" hidden',page)
        self.assertIn("$('isoChoose').onclick=()=>$('isoFile').click()",page)
        self.assertIn("['isoFile','isoChoose','isoStore'])$(id).disabled=busy",page)
        self.assertIn("const store=$('isoStore').value;setISOInputBusy(true);",page)
        self.assertIn("setISOInputBusy(false);return;",page)
        self.assertIn("svg('move')+'Move'",page)
        self.assertNotIn('Move…',page)

    def test_disk_move_action_matches_theme(self):
        page=(Path(__file__).parent/'templates'/'views'/'migrate.html').read_text()
        self.assertIn("open.className='b';open.id='mgOpen'",page)
        self.assertIn('</svg>Move to another disk',page)
        self.assertNotIn('Move to another disk…',page)
        self.assertNotIn('open.style.cssText',page)

    @unittest.skipUnless(shutil.which("node"), "Node.js required for simulated VM form tests")
    def test_vm_create_controller(self):
        subprocess.run(["node", "--test", str(Path(__file__).parent/'test_vm_create_ui.js')], check=True, timeout=30)

    def test_unified_vm_create_form(self):
        page=(Path(__file__).parent/'pages'/'vms.html').read_text()
        form=page.split('<dialog id="editor">',1)[1].split('</dialog>',1)[0]
        self.assertNotIn('name="os"',form)
        self.assertNotIn('Windows 10 / 11',form)
        for field in ('f_secure_boot','f_tpm','f_autostart','f_disk_bus','f_nic_model','f_clock','f_video','f_sound','f_hyperv'):
            self.assertIn('id="'+field+'"',form)
        self.assertIn("secure.disabled=!uefi||!caps.secure_boot;secure.checked=!secure.disabled;",page)
        self.assertIn("tpm.disabled=!caps.tpm",page)
        self.assertIn("if(!c?.create_options)",page)
        self.assertIn("options:{secure_boot:",page)
        self.assertIn("disk_bus:$('f_disk_bus').value,nic_model:$('f_nic_model').value",page)

    def test_vm_tabs_share_vertical_spacing(self):
        page=(Path(__file__).parent/'pages'/'vms.html').read_text()
        self.assertIn('#detail{--tab-gap:12px}',page)
        self.assertIn('margin:4px 0 var(--tab-gap)',page)
        self.assertIn('#tabBody{display:flex;flex-direction:column;gap:var(--tab-gap);min-width:0}',page)
        self.assertIn('gap:var(--tab-gap,12px)',page)
        self.assertNotIn("acts.style.marginTop",page)
        self.assertNotIn("list.style.marginTop",page)
        self.assertIn("editorGroup.append(ed.box,ed.stat)",page)
        self.assertIn("editorGroup,(()=>{const b=el('div','savebar')",page)
        # The shared parent separates explanatory paragraphs and panels; they
        # must remain its direct children in every tab, including after redraw.
        self.assertIn("body.append(el('p','note','Rules apply at once",page)
        self.assertIn("body.append(el('p','note',d.running?",page)
        self.assertIn("body.replaceChildren(el('p','note','The full libvirt domain XML",page)

    def test_vm_summary_actions_and_page_header(self):
        page=(Path(__file__).parent/'pages'/'vms.html').read_text()
        self.assertIn('<header id="vmHeader"><h1>Virtual machines</h1>',page)
        self.assertIn('#topActions{margin-left:auto;align-items:center}',page)
        self.assertIn("$('vmHeader').hidden=true;renderHead()",page)
        self.assertIn("$('vmHeader').hidden=false;refresh()",page)
        self.assertIn("smallBtn('Clone','copy'",page)
        self.assertIn("smallBtn('Delete','trash'",page)
        self.assertNotIn("smallBtn('Clone…'",page)
        self.assertNotIn("smallBtn('Delete…'",page)

    def test_shares_header_tools_align_right(self):
        page=(Path(__file__).parent/'templates'/'views'/'shares.html').read_text()
        self.assertIn('#shView>header>div:first-child{flex:1 1 360px;min-width:0}',page)
        self.assertIn('#shView>header>.tools{display:flex;flex:0 1 auto;',page)
        self.assertIn('margin-left:auto;justify-content:flex-end;align-items:center;',page)
        self.assertNotIn('#shView>header>div{flex:1;',page)

    def test_vm_form_hints_do_not_stretch_controls(self):
        page=(Path(__file__).parent/'pages'/'vms.html').read_text()
        self.assertIn('.f>label:not(.chk)>:is(input,select){width:100%;min-width:0;height:32px;min-height:32px}',page)
        self.assertIn('grid-template-rows:subgrid',page)
        self.assertIn('.field-title{grid-row:1}',page)
        self.assertIn('.field-control,.f:has(>label:not(.chk))>label.chk>.check-line,.f>.field-action>button{grid-row:2}',page)
        self.assertIn('.hint{grid-row:3}',page)
        self.assertIn("l.append(el('span','field-title',label),control)",page)
        self.assertIn("const line=el('span','check-line');line.append(c,label)",page)
        self.assertIn("const action=el('div','field-action')",page)

    def test_dashboard_form_controls_align_with_hints(self):
        base=Path(__file__).parent/'templates'/'views'
        compose=(base/'docker.html').read_text()
        self.assertIn('grid-template-rows:subgrid',compose)
        self.assertIn('.field-control{grid-row:2}',compose)
        self.assertIn('.field-note{grid-row:3}',compose)
        self.assertIn("notes=mk('span','field-note')",compose)
        self.assertIn("input,notes);return l",compose)
        self.assertIn("#dkSetup .hint{color:var(--muted);font-size:11.5px;margin:0}",compose)
        self.assertIn(".field-note{display:flex;flex-direction:column;gap:4px",compose)
        self.assertIn(".path-hint,.msg,.validation):not(:empty){display:block;margin:4px 0 0}",compose)
        self.assertNotIn("#dockerView .hint{font-size:12px;color:var(--muted);margin:-",compose)
        containers=(base/'containers.html').read_text()
        self.assertIn('grid-template-rows:subgrid',containers)
        self.assertIn('.check-line{grid-row:2}',containers)
        self.assertIn('height:32px;min-height:32px',containers)

    @unittest.skipUnless(shutil.which("node"), "Node.js required for simulated Compose form tests")
    def test_compose_form_validation_controller(self):
        subprocess.run(["node", "--test", str(Path(__file__).parent/'test_docker_form_ui.js')], check=True, timeout=30)

    def test_saved_projects(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        view=page.split(b'<section id="dockerView"',1)[1].split(b'</script>',1)[0]
        for item in (b"call('compose/projects')", b"call('compose/projects/action'", b'id="dkRestore" checked', b"$('dkRestore').checked=v!=='ram'",
                     b"action:cb.checked?'restore-on':'restore-off'", b'id="dkActPw"'.replace(b'id="dkActPw"',b"i.id='dkActPw'")):
            self.assertIn(item,view,item)

    def test_shares_view(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        view=page.split(b'<section id="shView"',1)[1].split(b'</script>',1)[0]
        for item in (b"api('shares')", b"api('shares/save'", b"api('shares/delete'", b"api('shares/users'", b"id:'shAdminPw'",
                     b"'\\\\\\\\'+host", b"'smb://'+host", b'Guests on the network may read', b'not installed on this server yet'):
            self.assertIn(item,view,item)
        # Share data is written with textContent, never as HTML.
        self.assertNotIn(b'innerHTML',view.replace(b's.innerHTML=d;return s',b''))
        self.assertIn(b'id="shareTab"',page)
        self.assertIn(b'renderShares(data.shares)',page)
        self.assertIn(b'href="#shares" class="wlink"',page)
        files=(Path(__file__).parent/'pages'/'files.html').read_bytes()
        self.assertIn(b"host.openShares('/'+rel)",files)
        self.assertIn(b"window.openShares=path=>",page)
        self.assertIn(b"host.authFetch('api/v1/shares')",files)

    def test_containers_view(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        view=page.split(b'<section id="ctView"',1)[1].split(b'</section>\n<section',1)[0]
        for item in (b"'docker/containers/'+enc(name)+'/logs?tail='", b"'docker/containers/'+enc(dlg.target)+'/'+dlg.kind", b"api('docker/job')",
                     b"api('docker/networks')", b'id="ctDlgPassword"', b'Pull the latest version of the image first', b'Also delete its anonymous volumes',
                     b"api('docker/bulk'", b'id="ctAll"', b'id="ctBulk"', b"dlg.action==='remove'?{password}:{}"):
            self.assertIn(item,view)
        # Values from Docker are written with textContent, never as HTML.
        self.assertNotIn(b'.innerHTML=d',view.replace(b's.innerHTML=d;return s',b''))
        self.assertIn(b"['docker','containers','disks','shares','vms','files','updates','watchdog']",page)
        self.assertIn(b'href="#containers" class="wlink"',page)
        self.assertIn(b"location.hash='#containers/'+encodeURIComponent(c.name)",page)

    def test_disks_view(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        view=page.split(b'<section id="dkView"',1)[1].split(b'</section>',1)[0]
        for item in (b"api('disks')", b"api('disks/op'", b"api('disks/job')", b"'/smart'", b'Type ${d.name} to confirm', b'Mount it again at every boot',
                     b"['table','wipe','format','resize','delete']", b'Server password'):
            self.assertIn(item,view)
        self.assertNotIn(b'.innerHTML=d',view.replace(b's.innerHTML=d;return s',b''))
        self.assertIn(b'href="#disks"',page)

    def test_overview_section_order(self):
        page = Client(HTTP_HOST='valkyrie.local').get('/').content
        markers = (b'id="overview"', b'id="resources"', b'<section class="apps" aria-label="Apps">',
                   b'<div class="workloads">', b'id="vmPanel"', b'id="ctPanel"', b'id="dockerView"')
        positions = [page.index(marker) for marker in markers]
        self.assertEqual(positions, sorted(positions))

    def test_workload_cards_keep_content_inside_the_card(self):
        base=Path(__file__).parent
        page=(base/'templates'/'index.html').read_text()
        # A definite zero-minimum grid column prevents unbroken names, tags
        # and statuses from growing the implicit track past the card.
        for rule in (
            'display:grid;grid-template-columns:minmax(0,1fr);min-width:0;container-type:inline-size;container-name:workload',
            '.vmt{display:grid;grid-template-columns:30px minmax(0,1fr) auto',
            '.vmn{font-weight:650;min-width:0;overflow-wrap:anywhere}',
            '@container workload (max-width:245px)',
            '.vms{grid-column:2;grid-row:2;justify-self:start}',
            '.vms i{width:7px;height:7px;flex:none',
            '.vmtags>:is(span,a){max-width:100%;min-width:0;overflow-wrap:anywhere}',
            '.vmm{display:grid;grid-template-columns:repeat(2,minmax(0,1fr))',
            '.wgrid{display:grid;grid-template-columns:repeat(auto-fill,minmax(min(100%,220px),1fr))',
            '.appcard:has(>.appedit) .top{padding-right:24px}',
            '.appcard .foot{flex-wrap:wrap}',
        ):
            self.assertIn(rule,page)
        vm=(base/'pages'/'vms.html').read_text()
        self.assertIn('.vm-top{display:grid;grid-template-columns:36px minmax(0,1fr) auto',vm)
        self.assertIn('@container vm-card (max-width:245px)',vm)
        self.assertIn('.tag{max-width:100%;min-width:0;overflow-wrap:anywhere',vm)
        shares=(base/'templates'/'views'/'shares.html').read_text()
        self.assertIn('#shView .card h4>span:last-child{min-width:0;overflow-wrap:anywhere}',shares)
        self.assertIn('#shView .grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(min(100%,330px),1fr))',shares)

    def test_apps_has_no_metadata_footer(self):
        page = Client(HTTP_HOST='valkyrie.local').get('/').content
        self.assertNotIn(b'Docker metadata:', page)
        self.assertNotIn(b'Apps are detected from running containers and open ports', page)
        self.assertNotIn(b"$('docker')", page)
        self.assertIn(b'id="error"', page)

    def test_vm_page_and_novnc(self):
        c=Client(HTTP_HOST='valkyrie.local')
        r=c.get('/vms/')
        self.assertEqual(r.status_code,200)
        for item in (b"host.authFetch(target",b"api/v1/vms",b"/__valkyrie/api/v1/isos/upload?",b"/__valkyrie/novnc/core/rfb.js",b"'valkyrie.'+proof()"):
            self.assertIn(item,r.content)
        for old in (b'/api/unlock',b'id="password"',b'Authorization',b'ws?ticket'):
            self.assertNotIn(old,r.content)
        from homepage import views
        with tempfile.TemporaryDirectory() as t:
            base=Path(t)/'novnc';(base/'core').mkdir(parents=True);(base/'core'/'rfb.js').write_text('export default 1')
            (Path(t)/'secret.js').write_text('x')
            with patch.object(views,'NOVNC',base):
                ok=c.get('/novnc/core/rfb.js')
                self.assertEqual((ok.status_code,ok['Content-Type']),(200,'text/javascript'))
                for bad in ('/novnc/../secret.js','/novnc/core/../../secret.js','/novnc/core/missing.js','/novnc/core/rfb.py'):
                    self.assertEqual(c.get(bad).status_code,404,bad)

    def test_vendored_xterm(self):
        c=Client(HTTP_HOST='valkyrie.local')
        r=c.get('/static/xterm/xterm.js')
        self.assertEqual((r.status_code,r['Content-Type']),(200,'text/javascript'))
        self.assertEqual(c.get('/static/xterm/xterm.css')['Content-Type'],'text/css')
        for bad in ('/static/xterm/LICENSE','/static/../homepage/settings.py','/static/xterm/missing.js'):
            self.assertEqual(c.get(bad).status_code,404,bad)

    def test_terminal_panel_controls(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        # The header icon toggles; links to #.../terminal only open.
        self.assertIn(b"openTerminal(true);",page)
        self.assertIn(b"if(toggle&&terminalOpen&&!terminalMinimized)",page)
        # Ctrl +/-/0 change the terminal font, not the page zoom.
        self.assertIn(b'attachCustomKeyEventHandler',page)
        self.assertIn(b"{Equal:1,NumpadAdd:1,Minus:-1,NumpadSubtract:-1,Digit0:0,Numpad0:0}",page)
        # Padding sits on .xterm (which the fit addon subtracts), so columns never run under the scrollbar.
        self.assertIn(b'#terminalScreen .xterm{height:100%;padding:4px 0 0 8px}',page)
        self.assertNotIn(b'max-width:1360px',page)

    def test_terminal_tabs(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        for item in (b'id="termTabs"',b'id="termNew"',b'id="termInfoBtn"',b'id="termPop"',b'id="termEndDlg"',
                     b"termApi('sessions')",b"'sessions/'+encodeURIComponent(x.name)+'/rename'",b"'sessions/'+encodeURIComponent(name)+'/close'",
                     b'&session=${encodeURIComponent(name)}',b"location.hash.startsWith('#terminal/')",b'terminal-page'):
            self.assertIn(item,page)
        # Session data is written as text, never HTML.
        js=page.split(b'function renderTabs',1)[1].split(b'async function refreshSessions',1)[0]
        self.assertNotIn(b'innerHTML',js)

    def test_terminal_right_click_menu(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        for item in (b'id="termMenu"',b'data-act="copy"',b'data-act="paste"',b'data-act="all"',
                     b"scr.addEventListener('contextmenu'",b"if(e.button===2){e.stopPropagation();e.preventDefault();}",
                     b"e.shiftKey&&e.code==='KeyC'",b'navigator.clipboard.writeText(text)',b'term.paste(text)'):
            self.assertIn(item,page)

    def test_scan_and_uptime_in_top_bar(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        bar=page.split(b'<div class="hostbar"',1)[1].split(b'<aside',1)[0]
        for item in (b'id="scanState"',b'id="liveDot"',b'id="uptime"'):
            self.assertIn(item,bar)
            self.assertEqual(page.count(item),1)
        self.assertNotIn(b'HOME NETWORK',page)

    def test_files_page(self):
        r=Client(HTTP_HOST='valkyrie.local').get('/files/')
        self.assertEqual(r.status_code,200)
        self.assertIn(b"host.authFetch('api/v1/files/'",r.content)

    def test_overview_uses_backend_api(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        for item in (b'id="resources"',b'id="cpuRing"',b'id="ramRing"',b'id="diskRing"',b'id="netSpark"',
                     b"authFetch('api/v1/overview')",b"authFetch('api/v1/apps/logos')",b"authFetch('api/v1/apps/icons?q='",
                     b"authFetch('api/v1/apps',{method:'POST'",b'renderContainers(data.docker)'):
            self.assertIn(item,page)
        for legacy in (b"api/services/",b"api/deployments/",b"mergeInventory",b"backendOverview"):
            self.assertNotIn(legacy,page)

    def assertContainsPage(self,response):
        self.assertEqual(response.status_code,200)
        self.assertIn(b'api/v1/overview',response.content)


class ScriptSyntaxTests(unittest.TestCase):
    """Every inline script of the dashboard and its frames parses (needs Node.js)."""
    def test_scripts_parse(self):
        import re, shutil, subprocess
        node=shutil.which('node')
        if not node:
            self.skipTest('node not installed')
        c=Client(HTTP_HOST='valkyrie.local')
        for path in ('/','/files/','/vms/'):
            html=c.get(path).content.decode()
            scripts=re.findall(r'<script(?![^>]*\bsrc=)[^>]*>(.*?)</script>',html,re.S)
            self.assertTrue(scripts,path)
            for i,code in enumerate(scripts):
                with tempfile.NamedTemporaryFile('w',suffix='.mjs' if 'import ' in code.split('\n',1)[0] else '.js',delete=False) as f:
                    f.write(code)
                try:
                    r=subprocess.run([node,'--check',f.name],capture_output=True,text=True)
                finally:
                    os.unlink(f.name)
                self.assertEqual(r.returncode,0,f'{path} script {i}: {r.stderr[:400]}')


class FaviconTests(unittest.TestCase):
    def test_favicon(self):
        c=Client(HTTP_HOST='valkyrie.local')
        self.assertIn(b'/favicon.ico?v=2', c.get('/').content)
        self.assertEqual(c.get('/favicon.ico?v=2')['Content-Type'],'image/svg+xml')


class PortableHostTests(unittest.TestCase):
    """Other installs use their own hostname, not the project's examples."""
    def test_hostname(self):
        c=Client(HTTP_HOST='localhost')
        with patch('homepage.views.socket.gethostname',return_value='Odin'):
            page=c.get('/').content
        self.assertIn(b"const secureHost='odin.local'",page)
        self.assertNotIn(b'valkyrie.local',page)
        self.assertNotIn(b'spandanhldr',page)
        self.assertNotIn(b'192.168.1.100',page)


class GpuCardTests(unittest.TestCase):
    def test_gpu_card_hidden_until_data(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        self.assertIn(b'id="gpuCard" hidden',page)
