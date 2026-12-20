"""Guest regressions using real Pillow, without attaching to an X display."""
from contextlib import nullcontext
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


class TextInput(unittest.TestCase):
    def setUp(self):
        self.display = Mock()
        self.xtest = Mock()
        self.enterContext(patch.object(stream, "d", self.display, create=True))
        self.enterContext(patch.object(stream, "xtest", self.xtest))
        self.enterContext(patch.object(stream.time, "sleep"))
        self.enterContext(patch.object(stream, "held", set()))

    def test_committed_text_has_explicit_unshifted_and_shifted_levels(self):
        text = "Case ABC xyZ 甲aZ09!@#_+?乙" * 2
        for offset in range(0, len(text), 4):
            stream.input_event({"type": "text", "text": text[offset:offset+4]}, offset)
        rows = self.display.change_keyboard_mapping.call_args_list
        events = self.xtest.fake_input.call_args_list
        self.assertEqual(len(rows), len(text))
        self.assertEqual(len(events), len(text) * 2)
        for i, char in enumerate(text):
            code = 220 + i % 32
            sym = ord(char) if ord(char) < 256 else 0x01000000 | ord(char)
            self.assertEqual(rows[i].args, (code, [[sym, sym]]))
            self.assertEqual(events[2*i].args, (self.display, stream.X.KeyPress, code))
            self.assertEqual(events[2*i+1].args, (self.display, stream.X.KeyRelease, code))
        self.assertFalse(stream.held)

    def test_task_gesture_preserves_owner_shift_and_drag(self):
        keys = [0] * 32
        keys[50 // 8] = 1 << (50 % 8)
        self.display.query_keymap.return_value = keys
        with patch.object(stream, "serialized_input", nullcontext), \
             patch.object(stream, "root", create=True) as root:
            self.assertTrue(stream.task_input({"type": "text", "text": "a"}))
            events = self.xtest.fake_input.call_args_list
            self.assertEqual(events[0].args, (self.display, stream.X.KeyRelease, 50))
            self.assertEqual(events[-1].args, (self.display, stream.X.KeyPress, 50))
            self.assertFalse(stream.held)
            root.query_pointer.return_value.mask = 256
            self.assertFalse(stream.task_input({"type": "click", "code": 1, "x": 3, "y": 4}))
            self.assertFalse(stream.task_input({"type": "key", "code": 50}))
            self.assertEqual(len(events), 4)
            root.query_pointer.return_value.mask = 0
            self.assertTrue(stream.task_input({"type": "click", "code": 1, "x": 3, "y": 4}))
            self.assertFalse(stream.held)

    def test_interrupted_text_and_physical_shift_release(self):
        stream.input_event({"type": "key", "code": 50, "down": True})
        self.xtest.fake_input.side_effect = [None, InterruptedError()]
        with self.assertRaises(InterruptedError):
            stream.input_event({"type": "text", "text": "A"})
        self.xtest.fake_input.side_effect = None
        self.xtest.fake_input.reset_mock()
        stream.input_event({"type": "release"})
        self.assertCountEqual([call.args for call in self.xtest.fake_input.call_args_list],
                              [(self.display, stream.X.KeyRelease, code) for code in (50, 220)])
        self.assertFalse(stream.held)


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
