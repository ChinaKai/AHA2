"""One docker exec per viewer. Only JPEG frames and bounded input events cross stdio."""
from functools import lru_cache
import io
import json
import os
import select
import struct
import sys
import time

from PIL import Image, ImageDraw, ImageFont
from Xlib import X, display, error, protocol
from Xlib.ext import xtest

WIDTH, HEIGHT = 1280, 800
was_ready = "/tmp/runtime/window-ready"
held = set()
desktop = False


@lru_cache(maxsize=1)
def window_hint():
    # Nothing captured from the desktop while there is no target window.
    image = Image.new("RGB", (WIDTH, HEIGHT), "#202936")
    draw = ImageDraw.Draw(image)
    try:
        font = ImageFont.truetype("/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc", 22)
    except OSError:
        font = ImageFont.load_default()
    else:
        draw.text((640, 375), "窗口不可见，请切到完整桌面检查任务栏和托盘。", font=font, anchor="mm")
    draw.text((640, 425), "Switch to Desktop to check the taskbar and tray.", font=font, anchor="mm")
    return image


def windows():
    # Openbox lists managed clients from bottom to top. Keep same-application
    # windows, their transients and override-redirect menus. The projection
    # is a display preference for the owner, never an authorization boundary.
    stack = root.get_full_property(atom("_NET_CLIENT_LIST_STACKING"), X.AnyPropertyType)
    clients = []
    selected = set()
    if stack:
        for wid in stack.value:
            win = d.create_resource_object("window", wid)
            classes = win.get_wm_class() or ()
            if any(program in name.lower() for name in classes):
                selected.add(wid)
            clients.append(win)
    for win in clients:
        parent = win.get_wm_transient_for()
        if parent and parent.id in selected:
            selected.add(win.id)
    visible = [w for w in clients if w.id in selected and w.get_attributes().map_state == X.IsViewable]
    return clients, selected, visible


def activate(win, maximize=False):
    def send(name, values):
        event = protocol.event.ClientMessage(window=win, client_type=atom(name), data=(32, values))
        root.send_event(event, event_mask=X.SubstructureRedirectMask | X.SubstructureNotifyMask)
    if maximize:
        send("_NET_WM_STATE", [1, atom("_NET_WM_STATE_MAXIMIZED_HORZ"),
                               atom("_NET_WM_STATE_MAXIMIZED_VERT"), 1, 0])
    send("_NET_ACTIVE_WINDOW", [2, X.CurrentTime, 0, 0, 0])
    d.sync()


def capture(initial):
    if not desktop:
        clients, selected, visible = windows()
        if not visible:
            for win in reversed(clients):
                if win.id in selected:
                    win.map()
                    activate(win)
                    return None
            return None
        active = root.get_full_property(atom("_NET_ACTIVE_WINDOW"), X.AnyPropertyType)
        if initial or not active or not len(active.value) or active.value[0] not in selected:
            activate(visible[-1], initial and program == "mousepad" and len(visible) == 1)
            if initial:
                time.sleep(.08)
        for child in root.query_tree().children:
            attrs = child.get_attributes()
            if attrs.override_redirect and attrs.map_state == X.IsViewable:
                visible.append(child)
    raw = root.get_image(0, 0, WIDTH, HEIGHT, X.ZPixmap, 0xffffffff)
    screen = Image.frombytes("RGB", (WIDTH, HEIGHT), raw.data, "raw", "BGRX")
    if desktop:
        return screen
    view = Image.new("RGB", screen.size, "#202936")
    for win in visible:
        geo = win.get_geometry()
        pos = root.translate_coords(win, 0, 0)
        box = max(0, pos.x), max(0, pos.y), min(WIDTH, pos.x+geo.width), min(HEIGHT, pos.y+geo.height)
        if box[0] < box[2] and box[1] < box[3]:
            view.paste(screen.crop(box), box)
    return view


def next_image(initial):
    # X11 clients can disappear between enumeration and capture. Replace
    # stale pixels immediately and refocus the target once it returns.
    try:
        image = capture(initial)
    except (error.BadWindow, error.BadDrawable):
        image = None
    if image is None:
        return window_hint(), True
    return image, False


def input_event(event, text_offset=0):
    kind = event["type"]
    if kind == "release":
        for code, key in held:
            xtest.fake_input(d, X.KeyRelease if key else X.ButtonRelease, code)
        held.clear()
    elif kind == "text":
        # IME commits use spare keycodes inside this isolated X server. No
        # clipboard endpoint or host key injection is involved.
        for i, char in enumerate(event["text"]):
            code = 220 + (i + text_offset) % 32
            sym = ord(char)
            if sym >= 256:
                sym |= 0x01000000
            # XKB expands a lone uppercase keysym into a lower/upper pair.
            # A committed character is already final, on both Shift levels.
            d.change_keyboard_mapping(code, [[sym, sym]])
            d.sync()
            held.add((code, True))
            xtest.fake_input(d, X.KeyPress, code)
            xtest.fake_input(d, X.KeyRelease, code)
            held.discard((code, True))
            d.sync()
            time.sleep(.012)
    elif kind in ("key", "button", "move"):
        key = kind == "key"
        if not key:
            xtest.fake_input(d, X.MotionNotify, x=event["x"], y=event["y"])
        if kind != "move":
            code = event["code"]
            if event["down"]:
                held.add((code, key))
                xtest.fake_input(d, X.KeyPress if key else X.ButtonPress, code)
            else:
                held.discard((code, key))
                xtest.fake_input(d, X.KeyRelease if key else X.ButtonRelease, code)
    d.flush()


def stream():
    global desktop
    initial = True
    previous = None
    buf = b""
    remaining = ""
    offset = 0
    next_frame = 0
    last_input = last_frame = time.monotonic()
    while True:
        now = time.monotonic()
        if now - last_input > 25 or now - last_frame > 15:
            return
        if now >= next_frame:
            next_frame = now + .1
            image, initial = next_image(initial)
            if image != previous or now - last_frame > 4:
                out = io.BytesIO()
                image.save(out, "JPEG", quality=87, subsampling=0)
                data = out.getvalue()
                sys.stdout.buffer.write(struct.pack(">I", len(data)) + data)
                sys.stdout.buffer.flush()
                previous, last_frame = image, now
        # Limit each IME slice so frames, key release and disconnects get
        # serviced between chunks. Preserve event order and bound the queue.
        timeout = 0 if remaining or b"\n" in buf else max(0, next_frame - time.monotonic())
        if select.select([0], [], [], timeout)[0]:
            chunk = os.read(0, 4096)
            if not chunk:
                return
            last_input = time.monotonic()
            buf += chunk
            if len(buf) > 65536:
                return
        if not remaining and b"\n" in buf:
            line, buf = buf.split(b"\n", 1)
            event = json.loads(line)
            if event["type"] == "view":
                desktop = event["desktop"]
                previous, initial = None, True
            elif event["type"] == "text":
                remaining, offset = event["text"], 0
            else:
                input_event(event)
        if remaining:
            input_event({"type": "text", "text": remaining[:4]}, offset)
            remaining, offset = remaining[4:], offset + 4


def check_window():
    # Minimized clients are still managed. WeChat can withdraw its last
    # window into the system tray after its first successful launch.
    for _ in range(4):
        try:
            if windows()[1] or (program == "wechat" and os.path.isfile(was_ready)):
                return True
        except (error.BadWindow, error.BadDrawable):
            pass
        time.sleep(.08)
    return False


if __name__ == "__main__":
    checking = sys.argv[1:] == ["--ready"]
    for attempt in range(100):
        try:
            d = display.Display()
            break
        except (error.DisplayConnectionError, OSError):
            if not checking:
                raise
            time.sleep(.1)
    else:
        sys.exit(1)
    root = d.screen().root
    atom = d.intern_atom
    program = os.environ["AHA_PROGRAM"]
    if sys.argv[1:] == ["--check"]:
        sys.exit(0 if check_window() else 1)
    if checking:
        for _ in range(200):
            try:
                if windows()[2]:
                    with open(was_ready, "w"):
                        pass
                    sys.exit(0)
            except error.BadWindow:
                pass
            time.sleep(.1)
        sys.exit(1)

    try:
        stream()
    finally:
        input_event({"type": "release"})
        d.sync()
