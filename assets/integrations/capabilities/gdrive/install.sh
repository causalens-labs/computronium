#!/bin/sh
# Installs rclone from its pinned release .deb checked against its sha256, and gdrive-check (root/) for the gdrive skill; no credentials.
set -eu
VERSION=1.76.0
ARCH="$(dpkg --print-architecture)"
case "$ARCH" in
  amd64) SHA256=9db7ee9b725bce7cdd195b9183449a4c6fb93cad3e6578e70b87c0bc7f6062e9 ;;
  arm64) SHA256=c486d404ecbc4bb3d54052a0efaf9e652cf0d2c645e4523f7a2aefa112fe029c ;;
  *) echo "rclone: unsupported arch $ARCH" >&2; exit 1 ;;
esac
if ! command -v curl >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl
fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
deb="$tmp/rclone.deb"
curl -fsSL --retry 3 -o "$deb" "https://downloads.rclone.org/v$VERSION/rclone-v$VERSION-linux-$ARCH.deb"
echo "$SHA256  $deb" | sha256sum -c -
dpkg -i "$deb"
# An empty config silences rclone's "config file not found" notice; remotes are on-the-fly (:drive:) from env.
runuser -u worker -- mkdir -p /home/worker/.config/rclone
runuser -u worker -- touch /home/worker/.config/rclone/rclone.conf
# Fails the image build when the install did not take, as worker.
runuser -u worker -- env HOME=/home/worker rclone version
runuser -u worker -- gdrive-check --help >/dev/null
