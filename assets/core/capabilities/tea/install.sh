#!/bin/sh
# Installs the Gitea/Forgejo CLI tea, pinned and sha256-checked, into /usr/local/bin.
set -eu
TEA_VERSION=0.16.0
case "$(uname -m)" in
  x86_64 | amd64) TEA_ARCH=amd64 TEA_SHA256=9c142c8a0b31485eea2387031c1c404f12b7141075eb4ffbd7ced49441590636 ;;
  aarch64 | arm64) TEA_ARCH=arm64 TEA_SHA256=0e14a036322eeb1fc55e266acafeb8490e523ed99f9232034ae74861e2339879 ;;
  *) echo "tea: unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
if ! command -v curl >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl
fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/tea" "https://dl.gitea.com/tea/$TEA_VERSION/tea-$TEA_VERSION-linux-$TEA_ARCH"
echo "$TEA_SHA256  $tmp/tea" | sha256sum -c -
install -m 0755 "$tmp/tea" /usr/local/bin/tea
# Fails the image build when the install did not take.
tea --version
