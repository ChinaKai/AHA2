"""Guest regressions using real Pillow, without attaching to an X display."""
import sys
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, patch

from PIL import Image, ImageFont


class Gone(Exception):
    pass


xlib = Mock()
xlib.error = SimpleNamespace(BadWindow=Gone, BadDrawable=Gone)
with patch.dict(sys.modules, {"Xlib": xlib, "Xlib.ext": Mock()}):
    import stream


class WindowRecovery(unittest.TestCase):
    def setUp(self):
        stream.window_hint.cache_clear()

    def test_missing_font_and_window_then_return(self):
        original = ImageFont.truetype

        def unavailable(font, *args, **kwargs):
            if isinstance(font, str):
                raise OSError("font unavailable")
            return original(font, *args, **kwargs)

        recovered = Image.new("RGB", (1280, 800))
        with patch.object(ImageFont, "truetype", unavailable), \
                patch.object(stream, "capture", side_effect=[Gone(), None, recovered]) as capture:
            hint, initial = stream.next_image(False)
            self.assertTrue(initial)
            self.assertEqual(hint.size, recovered.size)
            self.assertGreater(len(hint.getcolors()), 1)
            retry, initial = stream.next_image(initial)
            self.assertIs(retry, hint)
            result, initial = stream.next_image(initial)
            self.assertIs(result, recovered)
            self.assertFalse(initial)
            capture.assert_called_with(True)

    def test_probe_recovers_from_destroyed_client(self):
        with patch.object(stream, "windows", side_effect=[Gone(), ([], set(), []), ([], {1}, [])]), \
                patch.object(stream, "program", "mousepad", create=True):
            self.assertTrue(stream.check_window())

    def test_absent_client_and_tray_have_different_readiness(self):
        with patch.object(stream, "windows", return_value=([], set(), [])), \
                patch.object(stream, "program", "wechat", create=True), \
                patch.object(stream.os.path, "isfile", side_effect=[False]*4 + [True]):
            self.assertFalse(stream.check_window())
            self.assertTrue(stream.check_window())


if __name__ == "__main__":
    unittest.main()
