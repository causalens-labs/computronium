#!/bin/sh
# Installs himalaya (pimalaya/himalaya), a pinned static release binary checked against its sha256, and email (root/), its wrapper for the email skill; no credentials.
set -eu
VERSION=3.0.0
case "$(uname -m)" in
  x86_64 | amd64) ARCH=x86_64 SHA256=508514408465f03578b36d2c57e7ad5bbcfd023193931d7524a3a36664a2128b ;;
  aarch64 | arm64) ARCH=aarch64 SHA256=2045bb610f8c6829866a5f89f5e0e91606c3612c66533ff93c7eebbf36c1815f ;;
  *) echo "himalaya: unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
if ! command -v curl >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl
fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/himalaya.tgz" "https://github.com/pimalaya/himalaya/releases/download/v$VERSION/himalaya.$ARCH-linux.tgz"
echo "$SHA256  $tmp/himalaya.tgz" | sha256sum -c -
tar -xzf "$tmp/himalaya.tgz" -C "$tmp" himalaya
install -m 0755 "$tmp/himalaya" /usr/local/bin/himalaya
# Fails the image build when the install did not take, as worker.
runuser -u worker -- env HOME=/home/worker himalaya --version | grep -qF "himalaya v$VERSION "
runuser -u worker -- email --help >/dev/null
