#!/bin/sh
# Checks the trace_analysis CLI that root/ ships in /usr/local/bin: stdlib Python, so it needs only python3 3.11+, from apt when missing.
# Its report's PDF and PNG come from the browser capability's Chromium, a dependency; without it report writes the HTML alone.
set -eu
if ! command -v python3 >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends python3
  apt-get clean
fi
# Fails the image build when python3 is too old or the CLI does not start, as worker.
python3 -c 'import sys; assert sys.version_info >= (3, 11), sys.version'
runuser -u worker -- env HOME=/home/worker trace_analysis --help >/dev/null
