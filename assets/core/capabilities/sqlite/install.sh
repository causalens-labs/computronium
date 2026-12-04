#!/bin/sh
# Installs the sqlite3 CLI from apt.
set -eu
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends sqlite3
# Fails the image build when the install did not take.
sqlite3 --version
