#!/bin/sh
# Installs Google's Antigravity CLI (agy) for the harness: the self-contained binary from its GitHub release, pinned and
# sha256-checked, rather than antigravity.google's install.sh, which takes the latest and updates itself.
set -eu
AGY_VERSION=1.6.2
# The sha256s are the GitHub release assets' digests.
case "$(uname -m)" in
  x86_64 | amd64) AGY_ARCH=x64 AGY_SHA256=5d27b2b25f8a142815bf412d9a0bbde5e0cba4839f04616e6032f142b190736a ;;
  aarch64 | arm64) AGY_ARCH=arm64 AGY_SHA256=857296f25ea145a2f435690a67bb9b5ffabcf1d6d9841be3d03a3a0cd0b25a69 ;;
  *) echo "agy: unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
if ! command -v curl >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl
fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
tarball="agy_cli_linux_$AGY_ARCH.tar.gz"
curl -fsSL --retry 3 -o "$tmp/$tarball" "https://github.com/google-antigravity/antigravity-cli/releases/download/$AGY_VERSION/$tarball"
echo "$AGY_SHA256  $tmp/$tarball" | sha256sum -c -
tar -xzf "$tmp/$tarball" -C "$tmp" antigravity
# Root-owned, so the self-update agy starts in the background cannot replace the pinned binary.
install -m 0755 "$tmp/antigravity" /usr/local/bin/agy
# Fails the image build when the install did not take.
[ "$(/usr/local/bin/agy --version)" = "$AGY_VERSION" ]
