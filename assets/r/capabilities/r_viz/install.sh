#!/bin/sh
# Installs ggplot2 companions: patchwork to compose plots, ggrepel for labels, plotly for interactive output, gt for tables, viridis palettes; pak takes P3M binaries and apt-installs their system deps.
set -eu
Rscript -e 'requireNamespace("pak", quietly = TRUE) || quit(status = 1)' || { echo "r_viz needs the r capability, pinned before it" >&2; exit 1; }
Rscript -e 'pak::pkg_install(c("ggplot2", "patchwork", "ggrepel", "plotly", "gt", "viridis"), ask = FALSE)'
chown -R worker:worker /home/worker/.R /home/worker/.cache/R
# Fails the image build when the install did not take.
Rscript -e 'for (p in c("ggplot2", "patchwork", "ggrepel", "plotly", "gt", "viridis")) if (!requireNamespace(p, quietly = TRUE)) stop("missing ", p)'
