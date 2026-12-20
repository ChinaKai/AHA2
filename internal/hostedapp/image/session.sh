#!/bin/sh
set -eu
umask 077
mkdir -p "$XDG_RUNTIME_DIR"
export XAUTHORITY="$XDG_RUNTIME_DIR/authority"
touch "$XAUTHORITY"
xauth add "$DISPLAY" . "$(mcookie)"
Xvfb "$DISPLAY" -screen 0 1280x800x24 -nolisten tcp -auth "$XAUTHORITY" &
for n in $(seq 1 100); do
    if xdpyinfo >/dev/null 2>&1; then break; fi
    sleep .1
done
xdpyinfo >/dev/null
exec dbus-run-session -- /bin/sh -eu -c '
    openbox &
    xsetroot -solid "#244964"
    tint2 &
    pcmanfm --desktop &
    case "$AHA_PROGRAM" in
        mousepad) exec mousepad --disable-server ;;
        wechat) exec /opt/wechat/wechat ;;
        *) exit 1 ;;
    esac
'
