"""Unit tests for the VM manager that need no QEMU, KVM or root. Run: python3 -m unittest test_vmd"""
import json
import os
import struct
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import vmd


def masked(opcode, payload, mask=b'\x01\x02\x03\x04'):
    n = len(payload)
    head = bytes([0x80 | opcode]) + (bytes([0x80 | n]) if n < 126 else bytes([0x80 | 126]) + struct.pack('!H', n))
    return head + mask + bytes(b ^ mask[i % 4] for i, b in enumerate(payload))


class WebsocketTests(unittest.TestCase):
    def test_frames(self):
        self.assertEqual(vmd.ws_frame(2, b'abc'), b'\x82\x03abc')
        self.assertEqual(vmd.ws_frame(2, b'x' * 300)[:4], b'\x82\x7e\x01\x2c')
        self.assertEqual(vmd.ws_frame(2, b'x' * 70000)[:2], b'\x82\x7f')

    def test_parse(self):
        frame = masked(2, b'RFB 003.008\n')
        self.assertIsNone(vmd.ws_parse(bytearray(frame[:5])))          # incomplete: wait for more
        opcode, data, used = vmd.ws_parse(bytearray(frame + b'extra'))
        self.assertEqual((opcode, data, used), (2, b'RFB 003.008\n', len(frame)))
        self.assertEqual(vmd.ws_parse(bytearray(masked(2, b'y' * 1000)))[1], b'y' * 1000)
        with self.assertRaises(ValueError):                             # browsers must mask
            vmd.ws_parse(bytearray(b'\x82\x03abc'))
        with self.assertRaises(ValueError):                             # no 16 MiB+ frames
            vmd.ws_parse(bytearray(b'\x82\xff' + struct.pack('!Q', 2**40) + b'mask'))


class Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        base = Path(self.tmp.name) / 'ram'
        base.mkdir(mode=0o700)
        os.chown(base, 0, 0) if os.getuid() == 0 else None
        caps = {'cpus': 4, 'memory': 8 * 2**30, 'mem_available': 6 * 2**30, 'stores': {'ssd': False, 'ram': True},
                'uefi': False, 'bridge': False, 'secure_boot': True, 'tpm': True,
                'net': {'uplink': 'wlan0', 'wireless': True, 'subnet': '192.168.1.0/24', 'host_ip': '192.168.1.100',
                        'gateway': '192.168.1.1'}}
        self.patches = [patch.object(vmd, 'capabilities', return_value=caps),
                        patch.object(vmd, 'store_root', return_value=base),
                        patch.dict(vmd.STORES, {'ram': base}),
                        patch.object(vmd, 'free_bytes', return_value=100 * 2**30)]
        for p in self.patches:
            p.start()

    def tearDown(self):
        for p in self.patches:
            p.stop()
        self.tmp.cleanup()

    def ok(self, **extra):
        data = dict(name='web', storage='ram', cpus=2, memory=1024, disk_gb=2, network={'mode': 'nat', 'forwards': []})
        data.update(extra)
        return vmd.validate(data)

    def bad(self, message, **extra):
        with self.assertRaises(ValueError) as ctx:
            self.ok(**extra)
        self.assertIn(message, str(ctx.exception))


class ValidationTests(Base):
    def test_basic(self):
        cfg = self.ok()
        self.assertEqual((cfg['cpus'], cfg['memory'], cfg['firmware']), (2, 1024, 'bios'))
        self.assertRegex(cfg['mac'], r'^52:54:00(:[0-9a-f]{2}){3}$')

    def test_limits(self):
        self.bad('Name', name='Bad Name')
        self.bad('Name', name='iso')
        self.bad('Name', name='../etc')
        self.bad('CPUs', cpus=5)
        self.bad('Memory', memory=8 * 1024)                 # 1 GiB stays with the RAM-booted host
        self.bad('Disk size', disk_gb=0)
        self.bad('Disk size', disk_gb=4096)                 # RAM store limited by free memory
        self.bad('UEFI', firmware='uefi')
        self.bad('cannot start automatically', autostart=True)
        self.bad('Bridge br0 does not exist', network={'mode': 'bridge'})
        self.bad('Unknown network mode', network={'mode': 'macvtap'})

    def test_port_forwards(self):
        cfg = self.ok(network={'mode': 'nat', 'forwards': [{'proto': 'tcp', 'host': 2222, 'guest': 22}]})
        self.assertEqual(cfg['network']['forwards'], [{'proto': 'tcp', 'host': 2222, 'guest': 22}])
        for host in (22, 80, 443, 1023, 9443, 9446, 70000):
            self.bad('Port forward', network={'mode': 'nat', 'forwards': [{'proto': 'tcp', 'host': host, 'guest': 22}]})
        self.bad('Port forward', network={'mode': 'nat', 'forwards': [{'proto': 'tcp', 'host': 2222, 'guest': 22},
                                                                         {'proto': 'tcp', 'host': 2222, 'guest': 80}]})
        self.bad('Port forward', network={'mode': 'nat', 'forwards': [{'proto': 'sctp', 'host': 2222, 'guest': 22}]})

    def test_routed_ip(self):
        self.assertEqual(self.ok(network={'mode': 'routed', 'ip': '192.168.1.150'})['network']['ip'], '192.168.1.150')
        for ip in ('192.168.1.100', '192.168.1.1', '192.168.1.0', '192.168.1.255', '10.0.0.5', 'nonsense'):
            self.bad('LAN IP', network={'mode': 'routed', 'ip': ip})

    def test_iso_names(self):
        for name in ('../x.iso', 'x.img', '.hidden.iso', 'a b.iso'):
            with self.assertRaises(ValueError):
                vmd.iso_precheck('ram', name, 10)
        with self.assertRaises(ValueError):
            vmd.iso_path('ssd:../../etc/shadow')


class WindowsTests(Base):
    def setUp(self):
        super().setUp()
        self.patches.append(patch.object(vmd, 'free_bytes', return_value=500 * 2**30))
        self.patches[-1].start()
        vmd.capabilities.return_value = dict(vmd.capabilities.return_value, uefi=True,
                                             stores={'ssd': True, 'ram': True}, mem_available=60 * 2**30)

    def win(self, **extra):
        data = dict(name='win11', storage='ssd', cpus=4, memory=4096, disk_gb=64, os='windows',
                    firmware='bios', network={'mode': 'nat', 'forwards': []})
        data.update(extra)
        return vmd.validate(data)

    def test_profile(self):
        cfg = self.win()
        self.assertEqual((cfg['os'], cfg['firmware'], cfg['secure_boot'], cfg['tpm']), ('windows', 'uefi', True, True))
        for kwargs, message in (({'disk_gb': 20}, '32 GiB'), ({'memory': 1024}, '2048 MiB')):
            with self.assertRaises(ValueError) as ctx:
                self.win(**kwargs)
            self.assertIn(message, str(ctx.exception))
        self.assertEqual(self.ok()['os'], 'linux')

    def test_qemu_command(self):
        cfg = dict(self.win(), name='win11')
        folder, sockdir = Path('/vm/win11'), Path('/run/s/win11')
        with patch.object(vmd.os, 'access', return_value=True), \
                patch.object(vmd, 'secboot_files', return_value=('/fw/CODE.secboot.fd', '/fw/VARS.ms.fd')), \
                patch.object(vmd, 'sandbox_args', return_value=[]), patch.object(vmd, 'drop_privilege_args', return_value=['-run-with', 'user=valvm']), patch.object(vmd, 'iso_path', return_value=Path('/iso/win.iso')):
            cmd, kvm = vmd.build_command(cfg, folder, sockdir, ['-netdev', 'user,id=n0', '-device', 'e1000e,netdev=n0'])
        line = ' '.join(cmd)
        for part in ('q35,accel=kvm,smm=on', 'host,hv_relaxed', 'ide-hd,drive=disk0,bus=ide.0', 'base=localtime',
                     'tpm-tis,tpmdev=tpm0', '/run/s/win11/tpm/swtpm.sock', 'cfi.pflash01,property=secure,value=on',
                     'readonly=on,file=/fw/CODE.secboot.fd', 'ide-cd,drive=cd0,bus=ide.2,bootindex=0',
                     '4,sockets=1,cores=4,threads=1'):
            self.assertIn(part, line)
        self.assertNotIn('if=virtio', line)

    def test_nic_model(self):
        with patch.object(vmd, 'lan_ip', return_value='192.168.1.100'):
            win, _ = vmd.net_up({'network': {'mode': 'nat', 'forwards': []}, 'mac': '52:54:00:00:00:01', 'os': 'windows'}, None)
            lin, _ = vmd.net_up({'network': {'mode': 'nat', 'forwards': []}, 'mac': '52:54:00:00:00:01'}, None)
        self.assertIn('e1000e,netdev=n0,mac=52:54:00:00:00:01', win)
        self.assertIn('virtio-net-pci,netdev=n0,mac=52:54:00:00:00:01', lin)


class QemuVersionTests(unittest.TestCase):
    def probe(self, accepts):
        """Fake QEMU that accepts only the given option before -version."""
        def run(*cmd, check=True, timeout=30):
            ok = cmd[1] == accepts
            return type('R', (), {'returncode': 0 if ok else 1, 'stdout': 'QEMU emulator version 10.1.0\n' if ok else '',
                                  'stderr': '' if ok else f"qemu: {cmd[1]} {cmd[2]}: Invalid parameter\n"})
        vmd._HELP.pop('drop', None)
        return patch.object(vmd, 'run', side_effect=run)

    def test_drop_privileges_option(self):
        with self.probe('-run-with'):
            self.assertEqual(vmd.drop_privilege_args(), ['-run-with', 'user=valvm'])     # QEMU 9.1+ / 10
        with self.probe('-runas'):
            self.assertEqual(vmd.drop_privilege_args(), ['-runas', 'valvm'])             # QEMU <= 9.0
        with self.probe('-nothing'), self.assertRaises(ValueError) as ctx:
            vmd.drop_privilege_args()
        self.assertIn('will not be started as root', str(ctx.exception))
        vmd._HELP.pop('drop', None)


class StatusTests(unittest.TestCase):
    def test_public_status_has_no_secrets(self):
        vm = {'name': 'web', 'storage': 'ssd', 'state': 'running', 'cpus': 2, 'memory': 1024, 'disk_gb': 20,
              'firmware': 'bios', 'iso': 'ssd:secret-name.iso', 'autostart': True, 'mac': '52:54:00:aa:bb:cc',
              'network': {'mode': 'nat', 'forwards': [{'proto': 'tcp', 'host': 2222, 'guest': 22}], 'ip': ''},
              'error': '/mnt/ssd/valkyrie-vms/web failed', 'disk_used': 5, 'started': 1.0, 'cpu': 3.0, 'rss': 10, 'accel': 'kvm'}
        with tempfile.TemporaryDirectory() as tmp, patch.object(vmd, 'listing', return_value=[vm]), \
                patch.object(vmd, 'lan_ip', return_value='192.168.1.100'), patch.object(vmd, 'STATUS', Path(tmp) / 'status.json'):
            vmd.write_status()
            text = (Path(tmp) / 'status.json').read_text()
            self.assertEqual(oct((Path(tmp) / 'status.json').stat().st_mode & 0o777), '0o644')
        data = json.loads(text)['vms'][0]
        for leaked in ('secret-name', '52:54:00', '/mnt/ssd', 'disk_used'):
            self.assertNotIn(leaked, text)
        self.assertEqual(data['network']['forwards'][0]['host'], 2222)


if __name__ == '__main__':
    unittest.main()
