#!/bin/sh
# Installs Node.js, the current LTS, from nodejs.org's sha256-checked tarball into /usr/local, unless node is this major or newer.
set -eu
NODE_VERSION=26.13.1
if node -e "process.exit(Number(+process.versions.node.split('.')[0] < ${NODE_VERSION%%.*}))" 2>/dev/null; then
  echo "node: $(node --version) already present, skipping"
  exit 0
fi
case "$(uname -m)" in
  x86_64 | amd64) NODE_ARCH=x64 NODE_SHA256=5c063e46bab0fbc1c17cc445d7ff129cbdcd0471be6ed83b6ab864f8143bc864 ;;
  aarch64 | arm64) NODE_ARCH=arm64 NODE_SHA256=89e1853138db51e8b82d3e98ba9c0d3f2956a28e5e55ea1b7e12d25aae92d5dd ;;
  *) echo "node: unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl libatomic1 xz-utils
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
tarball="node-v$NODE_VERSION-linux-$NODE_ARCH.tar.xz"
curl -fsSL --retry 3 -o "$tmp/$tarball" "https://nodejs.org/dist/v$NODE_VERSION/$tarball"
echo "$NODE_SHA256  $tmp/$tarball" | sha256sum -c -
tar -xJf "$tmp/$tarball" -C /usr/local --strip-components 1 --no-same-owner
apt-get clean
# Fails the image build when the install did not take.
[ "$(/usr/local/bin/node --version)" = "v$NODE_VERSION" ]
