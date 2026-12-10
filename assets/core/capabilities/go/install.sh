#!/bin/sh
# Installs the Go toolchain from dl.google.com's sha256-checked tarball into /usr/local/go, unless go is this version or newer.
# Go's toolchain switching (GOTOOLCHAIN=auto, the default) fetches the release a go.mod asks for from proxy.golang.org.
set -eu
GO_VERSION=1.27.5
if have="$(go env GOVERSION 2>/dev/null)" && [ "$(printf '%s\n' "go$GO_VERSION" "$have" | sort -V | head -n1)" = "go$GO_VERSION" ]; then
  echo "go: $have already present, skipping"
  exit 0
fi
case "$(uname -m)" in
  x86_64 | amd64) GO_ARCH=amd64 GO_SHA256=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91 ;;
  aarch64 | arm64) GO_ARCH=arm64 GO_SHA256=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb ;;
  *) echo "go: unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
if ! command -v curl >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl
  apt-get clean
fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
tarball="go$GO_VERSION.linux-$GO_ARCH.tar.gz"
curl -fsSL --retry 3 -o "$tmp/$tarball" "https://dl.google.com/go/$tarball"
echo "$GO_SHA256  $tmp/$tarball" | sha256sum -c -
rm -rf /usr/local/go
tar -xzf "$tmp/$tarball" -C /usr/local --no-same-owner
ln -sf /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/
# Fails the image build when the install did not take.
[ "$(/usr/local/bin/go env GOVERSION)" = "go$GO_VERSION" ]
runuser -u worker -- env HOME=/home/worker /usr/local/bin/go version
