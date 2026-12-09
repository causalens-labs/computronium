#!/bin/sh
# Downloads, verifies and starts the Computronium single-machine install.
set -eu

# The release signing public key (scripts/computronium_release.py keygen). Changing it breaks no install, only
# which releases this script accepts.
SIGNING_KEY='ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHgEwduGTLwGoPpqKC3P2Eg0oLteb5FzgKEXLeJZL5U1'
REPO=https://github.com/causalens-labs/computronium

usage() {
  cat <<'USAGE'
Usage: install.sh [--version VERSION] [--from DIR] [--no-start]

Install Computronium on this machine and start it. Downloads the latest release (or VERSION, e.g. 2026.12.04) from
GitHub, checks the release's signature over SHA256SUMS and the package's sha256, unpacks it into ~/computronium/app
(replacing an earlier install, keeping its data) and runs ~/computronium/app/bin/computronium, which asks a few
questions on the first run. --from DIR installs from a folder holding a release's files instead of downloading them.
--no-start only installs, for running it with ~/computronium/app/compose.yaml instead of the launcher, and needs no KVM.

  curl -fsSL https://computronium.causalens.com/install.sh | sh
  curl -fsSL https://computronium.causalens.com/install.sh | sh -s -- --version 2026.12.04
USAGE
}

die() { echo "install.sh: $*" >&2; exit 1; }

version='' from='' start=1
while [ $# -gt 0 ]; do
  case "$1" in
    -h | --help) usage; exit 0 ;;
    --version) [ $# -ge 2 ] || die "--version needs a value"; version=$2; shift 2 ;;
    --from) [ $# -ge 2 ] || die "--from needs a value"; from=$(cd "$2" && pwd); shift 2 ;;
    --no-start) start=0; shift ;;
    *) usage >&2; die "unknown argument $1" ;;
  esac
done

[ "$(id -u)" -ne 0 ] || die "do not run as root or with sudo: PostgreSQL and smolvm run as your user"
[ -n "$SIGNING_KEY" ] || die "this install.sh has no release signing key: get it from $REPO"

case "$(uname -s)-$(uname -m)" in
  Darwin-arm64) platform=darwin-arm64 ;;
  Darwin-x86_64) die "Intel Macs are not supported: smolvm has no Intel Mac build" ;;
  Linux-x86_64) platform=linux-amd64 ;;
  Linux-aarch64 | Linux-arm64) platform=linux-arm64 ;;
  *) die "unsupported platform $(uname -s) $(uname -m)" ;;
esac

if [ "$platform" != darwin-arm64 ]; then
  # With --no-start this host may run only the server or a storage node, which need no KVM; the infra node's systemd
  # unit gives its own kvm group.
  [ "$start" = 0 ] || [ -e /dev/kvm ] || die "/dev/kvm is missing: enable virtualization (KVM) for this machine"
  [ "$start" = 0 ] || { [ -r /dev/kvm ] && [ -w /dev/kvm ]; } ||
    die "no access to /dev/kvm: run 'sudo usermod -aG kvm $(id -un)', then log out and in again"
  command -v xz >/dev/null || die "xz is missing: install xz-utils (Debian, Ubuntu) or xz (Fedora, Arch)"
fi
command -v ssh-keygen >/dev/null ||
  die "ssh-keygen is missing, which checks the release signature: install openssh-client (Debian, Ubuntu) or openssh"
if [ -z "$from" ]; then
  command -v curl >/dev/null || command -v wget >/dev/null || die "curl or wget is missing"
fi

home="$HOME/computronium"
pidfile="$home/run/compc_service.pid"
if [ -f "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null; then die "Computronium is running: stop it first"; fi
mkdir -p "$home"
chmod 700 "$home"
# Downloads go next to the install, not to /tmp, which is often a small tmpfs.
tmp=$(mktemp -d "$home/.install.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

if [ -n "$version" ]; then base="$REPO/releases/download/v$version"; else base="$REPO/releases/latest/download"; fi
fetch() {
  if [ -n "$from" ]; then
    cp "$from/$1" "$tmp/$1" || die "$1 is missing in $from"
  elif command -v curl >/dev/null; then
    curl -fL --retry 3 --progress-bar -o "$tmp/$1" "$base/$1" || die "could not download $base/$1"
  else
    wget -q --show-progress -O "$tmp/$1" "$base/$1" || die "could not download $base/$1"
  fi
}

fetch SHA256SUMS
fetch SHA256SUMS.sig
printf 'computronium namespaces="computronium-release" %s\n' "$SIGNING_KEY" >"$tmp/allowed_signers"
ssh-keygen -Y verify -f "$tmp/allowed_signers" -I computronium -n computronium-release \
  -s "$tmp/SHA256SUMS.sig" <"$tmp/SHA256SUMS" >/dev/null ||
  die "SHA256SUMS is not signed by the Computronium release key (ssh-keygen -Y needs OpenSSH 8.1 or later)"

pkg=$(awk -v s="-$platform.tar.xz" '
  index($2, "computronium-") == 1 && substr($2, length($2) - length(s) + 1) == s { print $2 }' "$tmp/SHA256SUMS" |
  sort | tail -n 1)
[ -n "$pkg" ] || die "the release has no package for $platform"
want=$(awk -v f="$pkg" '$2 == f { print $1 }' "$tmp/SHA256SUMS")
echo "downloading $pkg"
fetch "$pkg"
if command -v sha256sum >/dev/null; then
  got=$(sha256sum "$tmp/$pkg" | cut -d' ' -f1)
else
  got=$(shasum -a 256 "$tmp/$pkg" | cut -d' ' -f1)
fi
[ "$got" = "$want" ] || die "$pkg does not match the signed SHA256SUMS"

rm -rf "$home/app.new"
mkdir "$home/app.new"
echo "unpacking $pkg into $home/app"
tar -xJf "$tmp/$pkg" -C "$home/app.new" --strip-components=1
rm -rf "$home/app"
mv "$home/app.new" "$home/app"
rm -rf "$tmp"
trap - EXIT
if [ "$start" = 0 ]; then
  echo "installed into $home/app; not started (--no-start)"
  exit 0
fi
# stdin is this script when piped from curl, so the launcher's questions read the terminal.
exec "$home/app/bin/computronium" </dev/tty
