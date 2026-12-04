#!/bin/sh
# Installs tidymodels with the ranger and xgboost engines; pak takes P3M binaries and apt-installs their system deps.
set -eu
Rscript -e 'requireNamespace("pak", quietly = TRUE) || quit(status = 1)' || { echo "r_ml needs the r capability, pinned before it" >&2; exit 1; }
Rscript -e 'pak::pkg_install(c("tidymodels", "ranger", "xgboost"), ask = FALSE)'
chown -R worker:worker /home/worker/.R /home/worker/.cache/R
# Fails the image build when the install did not take.
Rscript -e 'for (p in c("tidymodels", "ranger", "xgboost")) if (!requireNamespace(p, quietly = TRUE)) stop("missing ", p)'
