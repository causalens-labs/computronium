#!/bin/sh
# Installs R and its compilers from apt, then pak into worker's library on /home/worker; pak installs P3M binaries and their apt system deps as root.
set -eu
apt-get update
# confold keeps this capability's Renviron.site and Rprofile.site over the package's own.
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends -o Dpkg::Options::=--force-confold \
  ca-certificates curl r-base-core r-base-dev
lib="$(Rscript -e 'cat(Sys.getenv("R_LIBS_USER"))')"
install -d -o worker -g worker /home/worker/.R /home/worker/.R/library "$lib" /home/worker/.cache /home/worker/.cache/R
# pak's own repo has a static build with no dependencies; install.packages only warns on failure, so the library call fails it.
Rscript -e 'if (!requireNamespace("pak", quietly = TRUE)) install.packages("pak", repos = sprintf("https://r-lib.github.io/p/pak/stable/%s/%s/%s", .Platform$pkgType, R.Version()$os, R.Version()$arch)); library(pak)'
chown -R worker:worker /home/worker/.R /home/worker/.cache/R
# Fails the image build when the install did not take.
Rscript -e 'stopifnot(startsWith(find.package("pak"), "/home/worker/.R/library/"))'
