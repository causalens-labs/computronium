#!/bin/sh
# Installs git, git-lfs and an ssh client from apt; the lfs filters are in the payload's /etc/gitconfig, not `git lfs install`.
set -eu
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates git git-lfs openssh-client
# Fails the image build when the install did not take.
git --version
git lfs version
