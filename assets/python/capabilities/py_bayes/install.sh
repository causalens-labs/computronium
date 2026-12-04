#!/bin/sh
# Installs Bayesian modeling: PyMC, ArviZ for diagnostics and Bambi for formula models; g++ lets PyTensor compile its C backend.
set -eu
[ -x /home/worker/.venv/bin/python ] || { echo "py_bayes needs the python capability, pinned before it" >&2; exit 1; }
if ! dpkg -s g++ >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends g++
fi
# Resolves every installed Python capability's list together, so one cannot move a dependency another needs.
runuser -u worker -- env HOME=/home/worker uv pip install --python /home/worker/.venv/bin/python --prerelease disallow $(printf -- '-r %s ' /etc/comp/python.d/*.txt)
# Fails the image build when the install did not take.
dpkg -s g++ >/dev/null 2>&1
runuser -u worker -- env HOME=/home/worker /home/worker/.venv/bin/python -c 'import pymc, arviz, bambi'
