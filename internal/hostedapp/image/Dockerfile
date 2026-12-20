FROM docker.io/library/debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS common
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    xvfb xauth x11-utils x11-xserver-utils dbus-x11 openbox tint2 pcmanfm mousepad \
    python3-pil python3-xlib fonts-noto-cjk fonts-dejavu-core adwaita-icon-theme \
    ca-certificates && rm -rf /var/lib/apt/lists/* && \
    useradd --create-home --uid 1000 --shell /usr/sbin/nologin app && \
    install -d -o app -g app /home/app/Documents /home/app/Desktop
ENV HOME=/home/app DISPLAY=:99 XAUTHORITY=/tmp/runtime/authority LANG=C.UTF-8 XDG_RUNTIME_DIR=/tmp/runtime
WORKDIR /home/app
COPY session.sh stream.py /opt/aha/
ENTRYPOINT ["/bin/sh", "/opt/aha/session.sh"]
USER 1000:1000

FROM common AS editor
ENV AHA_PROGRAM=mousepad

FROM common AS wechat
USER root
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    curl libatomic1 libasound2 libnss3 libgbm1 libxss1 libxkbcommon-x11-0 libxcb-icccm4 \
    libxcb-image0 libxcb-keysyms1 libxcb-render-util0 libxcb-xinerama0 libxcb-cursor0 \
    libgl1 libegl1 libpulse0 libsecret-1-0 libnotify4 && rm -rf /var/lib/apt/lists/* && \
    curl --fail --proto '=https' --output /tmp/wechat.deb https://dldir1v6.qq.com/weixin/Universal/Linux/WeChatLinux_x86_64.deb && \
    (echo 'd5b21c6e21186a58b2c2fd41712a4ef90f9452735931a6b8500e85c5b0913b0b  /tmp/wechat.deb' | sha256sum -c - || { printf '%s%s\n' AHA2_WECHAT_ DIGEST_CHANGED >&2; exit 42; }) && \
    dpkg-deb -x /tmp/wechat.deb / && rm /tmp/wechat.deb
ENV AHA_PROGRAM=wechat
USER 1000:1000
