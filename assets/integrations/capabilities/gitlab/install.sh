#!/bin/sh
# Installs the GitLab CLI glab from its pinned release .deb checked against its sha256; no credentials, workers bring GITLAB_TOKEN.
set -eu
VERSION=1.131.0
ARCH="$(dpkg --print-architecture)"
case "$ARCH" in
  amd64) SHA256=e9e841f4bc62dfb0d6c30ada0aa70e22d9bb4879eba7571ef54998912cebe9ed ;;
  arm64) SHA256=ee85fd31636c25bdcea896c4383cf8ea54347666b89a4edcd1c477889be5abdf ;;
  *) echo "glab: unsupported arch $ARCH" >&2; exit 1 ;;
esac
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl git
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
deb="$tmp/glab.deb"
curl -fsSL --retry 3 -o "$deb" "https://gitlab.com/gitlab-org/cli/-/releases/v$VERSION/downloads/glab_${VERSION}_linux_$ARCH.deb"
echo "$SHA256  $deb" | sha256sum -c -
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$deb"
apt-get clean
# Fails the image build when the install did not take, as worker.
runuser -u worker -- env HOME=/home/worker glab version | grep -qF "glab $VERSION "
