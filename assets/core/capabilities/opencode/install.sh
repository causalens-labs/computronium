#!/bin/sh
# Installs opencode 2 for the harness: the self-contained Bun binary from @opencode/cli's platform package, pinned and sha512-checked, so no node or npm.
set -eu
OPENCODE_VERSION=2.4.3
# The sha512s are the npm registry's dist.integrity, in hex.
case "$(uname -m)" in
  x86_64 | amd64) OPENCODE_ARCH=x64 OPENCODE_SHA512=a26aa6c3139a69cc5dc3b86c1d167677b317ea2bd7d22514057dd6c5422b097c1c962156f71727923f3a327f827783cc9dcd400aa30a0dc3892a354420ef0d68 ;;
  aarch64 | arm64) OPENCODE_ARCH=arm64 OPENCODE_SHA512=a03cc345d7adf72fa92ab8692a96cbc418228e8db54269eb5f28f9169919602ae709afef53526af5d543243a57d62820338be7d1345bc14bc4e02ce5c7081c80 ;;
  *) echo "opencode: unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
if ! command -v curl >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl
fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
tarball="cli-linux-$OPENCODE_ARCH-$OPENCODE_VERSION.tgz"
curl -fsSL --retry 3 -o "$tmp/$tarball" "https://registry.npmjs.org/@opencode/cli-linux-$OPENCODE_ARCH/-/$tarball"
echo "$OPENCODE_SHA512  $tmp/$tarball" | sha512sum -c -
tar -xzf "$tmp/$tarball" -C "$tmp" package/bin/opencode
install -m 0755 "$tmp/package/bin/opencode" /usr/local/bin/opencode
# Fails the image build when the install did not take.
[ "$(/usr/local/bin/opencode --version)" = "opencode v$OPENCODE_VERSION" ]
