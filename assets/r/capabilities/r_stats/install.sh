#!/bin/sh
# Installs regression and inference: fixest, lme4, sandwich and lmtest for robust errors, marginaleffects, broom and modelsummary for reporting, glmnet; pak takes P3M binaries and apt-installs their system deps.
set -eu
Rscript -e 'requireNamespace("pak", quietly = TRUE) || quit(status = 1)' || { echo "r_stats needs the r capability, pinned before it" >&2; exit 1; }
Rscript -e 'pak::pkg_install(c("fixest", "lme4", "sandwich", "lmtest", "marginaleffects", "broom", "modelsummary", "glmnet"), ask = FALSE)'
chown -R worker:worker /home/worker/.R /home/worker/.cache/R
# Fails the image build when the install did not take.
Rscript -e 'for (p in c("fixest", "lme4", "sandwich", "lmtest", "marginaleffects", "broom", "modelsummary", "glmnet")) if (!requireNamespace(p, quietly = TRUE)) stop("missing ", p)'
