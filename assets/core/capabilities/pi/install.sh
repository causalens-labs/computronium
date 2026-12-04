#!/bin/sh
# Installs pi (pi.dev) for the harness from npm, globally into /usr/local, pinned like smolvm_provision/setup.sh.
set -eu
PI_VERSION=1.6.0
command -v npm >/dev/null || { echo "pi: needs npm, pin platform:node before it" >&2; exit 1; }
npm install --global --ignore-scripts "@earendil-works/pi-coding-agent@$PI_VERSION"
# Fails the image build when the install did not take.
[ "$(/usr/local/bin/pi --version)" = "$PI_VERSION" ]
