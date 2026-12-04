#!/bin/sh
# Installs mise, pinned and sha256-checked, into /usr/local/bin; a repo's mise.toml brings its tools.
set -eu
MISE_VERSION=2026.8.8
case "$(uname -m)" in
  x86_64 | amd64) MISE_ARCH=x64 MISE_SHA256=1fce52a3656cf14bef6feeb9f0b90d545126a0bb598f0a69afbb9e4702f8f3e3 ;;
  aarch64 | arm64) MISE_ARCH=arm64 MISE_SHA256=76f570105249348a228af9411ca8c7869cfb4ca59de2d1dc025ac53305c5f1d5 ;;
  *) echo "mise: unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
if ! command -v curl >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl
fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/mise" "https://github.com/jdx/mise/releases/download/v$MISE_VERSION/mise-v$MISE_VERSION-linux-$MISE_ARCH"
echo "$MISE_SHA256  $tmp/mise" | sha256sum -c -
install -m 0755 "$tmp/mise" /usr/local/bin/mise
# Fails the image build when the install did not take.
mise --version
