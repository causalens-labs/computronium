#!/bin/sh
# Installs DeepSeek Harness (dsh) from root/'s lockfile, without install scripts: the prebuilt bindings npm unpacks are enough.
set -eu
DSH_VERSION=0.3.0-rc.4
command -v npm >/dev/null || { echo "dsh: needs npm, pin platform:node before it" >&2; exit 1; }
cd /usr/local/lib/dsh
npm ci --ignore-scripts --no-audit --no-fund
rm -rf /root/.npm
ln -sf /usr/local/lib/dsh/node_modules/.bin/dsh /usr/local/bin/dsh
# Fails the image build when the install did not take: npm ci exits 0 when it cannot fetch a platform's bindings.
[ "$(/usr/local/bin/dsh --version)" = "$DSH_VERSION" ]
node -e 'for (const m of ["node-pty", "koffi", "@vscode/ripgrep"]) require(m)'
