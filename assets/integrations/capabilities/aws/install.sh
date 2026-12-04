#!/bin/sh
# Installs AWS CLI v2 from its pinned official zip checked against its sha256; no credentials, workers bring an access key at run time.
set -eu
VERSION=2.42.2
ARCH="$(uname -m)"
case "$ARCH" in
  x86_64) SHA256=eb2181c8f391ee63acbadf53b13a80efe8702cbfef6a7da99a57e60631b47665 ;;
  aarch64) SHA256=efda2e5d9d01726f47c491a7b006f55611e682a0bdb08f4d65594e27bdc6ab30 ;;
  *) echo "aws: unsupported arch $ARCH" >&2; exit 1 ;;
esac
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl unzip
apt-get clean
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
zip="$tmp/awscli.zip"
curl -fsSL --retry 3 -o "$zip" "https://awscli.amazonaws.com/awscli-exe-linux-$ARCH-$VERSION.zip"
echo "$SHA256  $zip" | sha256sum -c -
unzip -q "$zip" -d "$tmp"
"$tmp/aws/install" --update --install-dir /usr/local/aws-cli --bin-dir /usr/local/bin
# Fails the image build when the install did not take, as worker.
runuser -u worker -- env HOME=/home/worker aws --version | grep -qF "aws-cli/$VERSION "
