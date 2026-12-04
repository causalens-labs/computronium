#!/bin/sh
# Installs uv, a pinned static release checked by sha256, then a managed CPython and the shared env /home/worker/.venv, all owned by worker.
set -eu
VERSION=0.13.6
PYTHON=3.13
case "$(uname -m)" in
  x86_64 | amd64) TRIPLE=x86_64-unknown-linux-gnu SHA256=f29c3e94ffabd7e6f3ba521dba169a9b7ec12100bf3257087f0f24f6123f3645 ;;
  aarch64 | arm64) TRIPLE=aarch64-unknown-linux-gnu SHA256=229e194255c7958d86d56e8790d969a6f74736592133f0dfd0076f754c642c1d ;;
  *) echo "python: unsupported arch $(uname -m)" >&2; exit 1 ;;
esac
if ! command -v curl >/dev/null 2>&1; then
  apt-get update
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl
fi
if [ "$(/usr/local/bin/uv --version 2>/dev/null | cut -d' ' -f2)" != "$VERSION" ]; then
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT
  curl -fsSL --retry 3 -o "$tmp/uv.tar.gz" "https://github.com/astral-sh/uv/releases/download/$VERSION/uv-$TRIPLE.tar.gz"
  echo "$SHA256  $tmp/uv.tar.gz" | sha256sum -c -
  tar -xzf "$tmp/uv.tar.gz" -C "$tmp"
  install -m 0755 "$tmp/uv-$TRIPLE/uv" "$tmp/uv-$TRIPLE/uvx" /usr/local/bin/
fi
# uv keeps its cache and managed pythons under worker's home by default; .python-version makes `uv init` and `uv venv` there pick the same interpreter.
echo "$PYTHON" > /home/worker/.python-version
chown worker:worker /home/worker/.python-version
runuser -u worker -- env HOME=/home/worker uv python install "$PYTHON"
[ -x /home/worker/.venv/bin/python ] || runuser -u worker -- env HOME=/home/worker uv venv --seed --python "$PYTHON" /home/worker/.venv
# Fails the image build when the install did not take.
[ "$(/usr/local/bin/uv --version | cut -d' ' -f2)" = "$VERSION" ]
runuser -u worker -- env HOME=/home/worker /home/worker/.venv/bin/python -c 'import sys; assert sys.version_info[:2] == (3, 13)'
