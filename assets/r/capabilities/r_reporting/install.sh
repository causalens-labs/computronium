#!/bin/sh
# Installs R Markdown and knitr reports, with pandoc from apt to render them; pak takes P3M binaries and apt-installs their system deps.
set -eu
Rscript -e 'requireNamespace("pak", quietly = TRUE) || quit(status = 1)' || { echo "r_reporting needs the r capability, pinned before it" >&2; exit 1; }
if ! dpkg -s pandoc >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends pandoc
fi
Rscript -e 'pak::pkg_install(c("rmarkdown", "knitr"), ask = FALSE)'
chown -R worker:worker /home/worker/.R /home/worker/.cache/R
# Fails the image build when the install did not take.
dpkg -s pandoc >/dev/null 2>&1
Rscript -e 'for (p in c("rmarkdown", "knitr")) if (!requireNamespace(p, quietly = TRUE)) stop("missing ", p)'
