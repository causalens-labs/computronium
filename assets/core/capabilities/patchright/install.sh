#!/bin/sh
# Installs Google Chrome stable, the real user binary and fingerprint, and Patchright into the shared Python env; Chrome runs headed on the display service.
set -eu
# Matches the pin in /etc/comp/python.d/patchright.txt.
PATCHRIGHT_VERSION=1.64.4
[ -x /home/worker/.venv/bin/python ] || { echo "patchright: needs the python capability, pinned before it" >&2; exit 1; }
[ -e /etc/sandbox/services.d/display.json ] || { echo "patchright: needs the display capability, pinned before it" >&2; exit 1; }
# Google's repo serves only the latest Chrome, so each image build takes the current stable; Chrome's postinst then replaces this repo entry with its own.
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl
curl -fsSL --retry 3 -o /usr/share/keyrings/google-chrome.asc https://dl.google.com/linux/linux_signing_key.pub
echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/google-chrome.asc] https://dl.google.com/linux/chrome/deb/ stable main" \
  > /etc/apt/sources.list.d/google-chrome.list
apt-get update
# Mesa gives WebGL on the display its llvmpipe renderer over GLX, as on a Linux desktop without a GPU driver; Chrome's deps mostly bring it already.
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends google-chrome-stable libgl1-mesa-dri libglx-mesa0
apt-get clean
# Resolves every installed Python capability's list together, so one cannot move a dependency another needs.
runuser -u worker -- env HOME=/home/worker uv pip install --python /home/worker/.venv/bin/python --prerelease disallow $(printf -- '-r %s ' /etc/comp/python.d/*.txt)
runuser -u worker -- env HOME=/home/worker /home/worker/.venv/bin/python -c 'import sys; from importlib.metadata import version; assert version("patchright") == sys.argv[1]' "$PATCHRIGHT_VERSION"
# Fails the build when Patchright cannot drive Chrome as worker, headless as the display is not up; RestoreOnStartup hangs --dump-dom.
check="$(mktemp -d)"
trap 'rm -rf "$check"' EXIT
chown worker:worker "$check"
timeout -k 10 120 runuser -u worker -- env HOME=/home/worker /home/worker/.venv/bin/python - "$check" <<'EOF'
import sys
from patchright.sync_api import sync_playwright
with sync_playwright() as p:
    context = p.chromium.launch_persistent_context(sys.argv[1], channel="chrome", headless=True)
    page = context.new_page()
    page.goto("data:text/html,<title>capability-ok</title>")
    assert page.title() == "capability-ok", page.title()
    context.close()
EOF
