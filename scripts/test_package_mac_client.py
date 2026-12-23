"""Verify that the staged Ikesu.app declares microphone and camera use."""
import importlib.util
from pathlib import Path
import plistlib
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("package_mac_client", ROOT / "scripts/package_mac_client.py")
packager = importlib.util.module_from_spec(spec)
spec.loader.exec_module(packager)


class MediaCaptureTest(unittest.TestCase):
    def test_app_declares_microphone_and_camera(self):
        pkg_dir = ROOT / "apps/mac-client"
        with tempfile.TemporaryDirectory() as temp:
            binary = Path(temp) / "binary"
            binary.write_bytes(b"")
            app = Path(temp) / "Ikesu.app"
            packager.stage_app_bundle(pkg_dir, binary, binary, app, "0.0.1")
            info = plistlib.loads((app / "Contents/Info.plist").read_bytes())
        self.assertTrue(info["NSMicrophoneUsageDescription"])
        self.assertTrue(info["NSCameraUsageDescription"])
        entitlements = plistlib.loads((pkg_dir / "Resources" / packager.ENTITLEMENTS_NAME).read_bytes())
        self.assertEqual(entitlements, {
            "com.apple.security.device.audio-input": True,
            "com.apple.security.device.camera": True,
        })


if __name__ == "__main__":
    unittest.main()
