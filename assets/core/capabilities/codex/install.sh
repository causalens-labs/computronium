#!/bin/sh
# Installs Codex for the harness from npm, globally into /usr/local so every command finds it.
set -eu
CODEX_VERSION=0.172.0
command -v npm >/dev/null || { echo "codex: needs npm, pin platform:node before it" >&2; exit 1; }
npm install --global "@openai/codex@$CODEX_VERSION"
# The native binary straight on PATH, skipping the node launcher's ~0.5s start on a 1-CPU sandbox.
native=$(find /usr/local/lib/node_modules/@openai/codex -path '*/vendor/*/bin/codex' -type f | head -n 1)
if [ -n "$native" ]; then ln -sf "$native" /usr/local/bin/codex; fi
# Fails the image build when the install did not take.
/usr/local/bin/codex --version | grep -qF "$CODEX_VERSION"
