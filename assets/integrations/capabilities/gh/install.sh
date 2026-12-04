#!/bin/sh
# Installs the GitHub CLI gh from its pinned release .deb checked against its sha256; no credentials, workers bring GH_TOKEN.
set -eu
VERSION=2.103.3
ARCH="$(dpkg --print-architecture)"
case "$ARCH" in
  amd64) SHA256=e3bafef96328d1a67de3a968bdfe1cc2ffd58cf6aba8b5e201356897ed06bb3d ;;
  arm64) SHA256=cac3ff84b60b68e64cca69f31f303210c26320361cc3286b773655d4226b7b06 ;;
  *) echo "gh: unsupported arch $ARCH" >&2; exit 1 ;;
esac
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
deb="$tmp/gh.deb"
curl -fsSL --retry 3 -o "$deb" "https://github.com/cli/cli/releases/download/v$VERSION/gh_${VERSION}_linux_$ARCH.deb"
echo "$SHA256  $deb" | sha256sum -c -
# apt, not dpkg -i, so the .deb's git dependency comes along.
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$deb"
apt-get clean
# Fails the image build when the install did not take, as worker.
runuser -u worker -- env HOME=/home/worker gh --version | grep -qF "gh version $VERSION "
