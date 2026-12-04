#!/bin/sh
# Installs an X server for headed browsers: Xvfb, the jwm window manager with xterm for its menu, and fonts a desktop has, as
# fonts are part of a browser's fingerprint, plus x11vnc for a human's live view; the display, wm and vnc services (root/) run them.
set -eu
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
  xvfb jwm xterm x11-utils x11vnc fonts-liberation fonts-noto-core fonts-noto-cjk fonts-noto-color-emoji fonts-dejavu-core
apt-get clean
# The image build's services check starts the display and fails it unless xdpyinfo connects.
for bin in Xvfb jwm xterm xdpyinfo x11vnc; do command -v "$bin" >/dev/null; done
jwm -p -f /usr/local/lib/display/jwmrc
