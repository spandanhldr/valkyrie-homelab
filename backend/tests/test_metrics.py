import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

import helpers  # noqa: F401
from valkyrie_api import metrics


class MetricsTests(unittest.TestCase):
    def test_system(self):
        metrics.system()
        data = metrics.system()
        for key in ('cpu', 'memory', 'storage', 'network', 'uptime', 'gpu'):
            self.assertIn(key, data)
        self.assertTrue(0 <= data['cpu']['percent'] <= 100)
        for mount in data['storage']['mounts']:
            self.assertNotIn(mount['fstype'], ('tmpfs', 'proc', 'overlay'))

    def test_degrade(self):
        with patch.object(metrics.psutil, 'virtual_memory', side_effect=OSError), \
             patch.object(metrics.psutil, 'net_io_counters', side_effect=OSError):
            data = metrics.system()
        self.assertIsNone(data['memory'])
        self.assertIsNone(data['network'])
        self.assertIsNotNone(data['cpu'])

    def test_sysfs_and_nvidia(self):
        with tempfile.TemporaryDirectory() as tmp:
            drm = Path(tmp)
            def put(rel, value):
                f = drm / rel
                f.parent.mkdir(parents=True, exist_ok=True)
                f.write_text(value)
            put('card0/device/vendor', '0x8086'); put('card0/device/uevent', 'DRIVER=i915\n')
            put('card0/gt_act_freq_mhz', '900'); put('card0/gt_RP0_freq_mhz', '1400')
            put('card0/power/rc6_residency_ms', '0')
            (drm / 'card0-HDMI-A-1').mkdir()
            put('card1/device/vendor', '0x1002'); put('card1/device/uevent', 'DRIVER=amdgpu\n')
            put('card1/device/gpu_busy_percent', '37'); put('card1/device/mem_info_vram_used', '1024')
            put('card1/device/mem_info_vram_total', '4096'); put('card1/device/pp_dpm_sclk', '0: 500Mhz\n1: 1800Mhz *\n2: 2600Mhz\n')
            put('card1/device/hwmon/hwmon1/temp1_input', '61000'); put('card1/device/hwmon/hwmon1/power1_average', '45300000')
            smi = type('R', (), {'stdout': 'NVIDIA GeForce RTX 3060, 12, 1500, 12288, 48, [N/A], 1320, 2100\n'})
            with patch.object(metrics, 'DRM', drm), patch.object(metrics.shutil, 'which', return_value='/usr/bin/nvidia-smi'), \
                 patch.object(metrics.subprocess, 'run', return_value=smi):
                metrics._gpu()
                time.sleep(0.3)
                intel, amd, nv = metrics._gpu()
        self.assertEqual((intel['name'], intel['freq'], intel['freq_max'], intel['util']), ('Intel Graphics', 900, 1400, 100))
        self.assertEqual((amd['util'], amd['freq'], amd['freq_max'], amd['temp'], amd['power']), (37, 1800, 2600, 61.0, 45.3))
        self.assertEqual((nv['name'], nv['util'], nv['power'], nv['vram_total']), ('GeForce RTX 3060', 12.0, None, 12288 * 1024 * 1024))

    def test_no_gpu(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(metrics, 'DRM', Path(tmp)), \
             patch.object(metrics.shutil, 'which', return_value=None):
            self.assertEqual(metrics._gpu(), [])


if __name__ == '__main__':
    unittest.main()
