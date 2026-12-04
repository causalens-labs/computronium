#!/bin/sh
# Installs Claude Code for the harness from npm, globally into /usr/local so every command finds it.
set -eu
CLAUDE_VERSION=2.1.331
command -v npm >/dev/null || { echo "claude: needs npm, pin platform:node before it" >&2; exit 1; }
npm install --global "@anthropic-ai/claude-code@$CLAUDE_VERSION"
# Fails the image build when the install did not take.
/usr/local/bin/claude --version | grep -qF "$CLAUDE_VERSION"
