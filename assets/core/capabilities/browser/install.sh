#!/bin/sh
# Installs one shared headless Chromium for Playwright and agent-browser under /opt/ms-playwright, pinned like smolvm_provision/setup.sh.
set -eu
PLAYWRIGHT_VERSION=1.63.0
AGENT_BROWSER_VERSION=0.38.2
command -v npm >/dev/null || { echo "browser: needs npm, pin platform:node before it" >&2; exit 1; }
# The payload's profile.d file holds the env; commands that do not source it get it from their worker spec's env.
. /etc/profile.d/browser.sh
npx -y "playwright@$PLAYWRIGHT_VERSION" install --with-deps chromium
for chrome in /opt/ms-playwright/chromium-*/chrome-linux*/chrome; do
  ln -sfn "$chrome" /opt/ms-playwright/chrome
done
# worker owns it, so Playwright can write its markers and install another revision there.
chown -R worker:worker /opt/ms-playwright
# Playwright's and agent-browser's default cache path, so commands find the browser without the profile.d env too.
mkdir -p /home/worker/.cache
ln -sfn /opt/ms-playwright /home/worker/.cache/ms-playwright
chown -h worker:worker /home/worker/.cache /home/worker/.cache/ms-playwright
npm install --global "agent-browser@$AGENT_BROWSER_VERSION"
apt-get clean
rm -rf /root/.npm
# Fails the image build when the install did not take: worker opens a page and reads it back.
[ -x /opt/ms-playwright/chrome ]
agent-browser --version
# Without the browser env, as a command whose step sets none would run it.
as_worker() { runuser -u worker -- env -i PATH=/usr/local/bin:/usr/bin:/bin HOME=/home/worker agent-browser "$@"; }
as_worker open 'data:text/html,<title>capability-ok</title>'
title="$(as_worker get title)"
as_worker close
case "$title" in *capability-ok*) ;; *) echo "browser: got title '$title'" >&2; exit 1 ;; esac
