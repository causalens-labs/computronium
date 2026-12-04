#!/bin/sh
# Installs classical statistics and tabular ML: scikit-learn, statsmodels and the two common gradient boosters.
set -eu
[ -x /home/worker/.venv/bin/python ] || { echo "py_ml needs the python capability, pinned before it" >&2; exit 1; }
if ! dpkg -s libgomp1 >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends libgomp1
fi
# Resolves every installed Python capability's list together, so one cannot move a dependency another needs.
runuser -u worker -- env HOME=/home/worker uv pip install --python /home/worker/.venv/bin/python --prerelease disallow $(printf -- '-r %s ' /etc/comp/python.d/*.txt)
# Fails the image build when the install did not take.
dpkg -s libgomp1 >/dev/null 2>&1
runuser -u worker -- env HOME=/home/worker /home/worker/.venv/bin/python -c 'import sklearn, statsmodels, xgboost, lightgbm'
