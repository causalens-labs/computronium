#!/bin/sh
# Installs plotting: matplotlib and seaborn for static figures, plotly and altair for interactive ones, vl-convert to render altair to PNG/SVG without a browser.
set -eu
[ -x /home/worker/.venv/bin/python ] || { echo "py_viz needs the python capability, pinned before it" >&2; exit 1; }
# Resolves every installed Python capability's list together, so one cannot move a dependency another needs.
runuser -u worker -- env HOME=/home/worker uv pip install --python /home/worker/.venv/bin/python --prerelease disallow $(printf -- '-r %s ' /etc/comp/python.d/*.txt)
# Fails the image build when the install did not take.
runuser -u worker -- env HOME=/home/worker /home/worker/.venv/bin/python -c 'import matplotlib, seaborn, plotly, altair, vl_convert'
