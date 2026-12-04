#!/bin/sh
# Installs and starts the Computronium single-machine install from a package folder.
set -eu

usage() {
  cat <<'EOF'
Usage: install.sh [DIR]

Install Computronium on this machine from DIR (default: this script's folder), which holds SHA256SUMS and
computronium-<version>-<os>-<arch>.tar.xz packages, then start it. It unpacks into
~/computronium/app (replacing an earlier install, keeping its data) and runs
~/computronium/app/bin/computronium, which asks a few questions on the first run.
EOF
}
# TODO: download the latest package from the GitHub release once there is one.
case "${1:-}" in -h | --help) usage; exit 0 ;; esac
dir=${1:-$(cd "$(dirname "$0")" && pwd)}

die() { echo "install.sh: $*" >&2; exit 1; }

[ "$(id -u)" -ne 0 ] || die "do not run as root or with sudo: PostgreSQL and smolvm run as your user"

case "$(uname -s)-$(uname -m)" in
  Darwin-arm64) platform=darwin-arm64 ;;
  Darwin-x86_64) die "Intel Macs are not supported: smolvm has no Intel Mac build" ;;
  Linux-x86_64) platform=linux-amd64 ;;
  Linux-aarch64 | Linux-arm64) platform=linux-arm64 ;;
  *) die "unsupported platform $(uname -s) $(uname -m)" ;;
esac

if [ "$platform" != darwin-arm64 ]; then
  [ -e /dev/kvm ] || die "/dev/kvm is missing: enable virtualization (KVM) for this machine"
  [ -r /dev/kvm ] && [ -w /dev/kvm ] ||
    die "no access to /dev/kvm: run 'sudo usermod -aG kvm $(id -un)', then log out and in again"
  command -v xz >/dev/null || die "xz is missing: install xz-utils (Debian, Ubuntu) or xz (Fedora, Arch)"
fi

pkg=$(cd "$dir" && ls computronium-*-"$platform".tar.xz 2>/dev/null | sort | tail -n 1)
[ -n "$pkg" ] || die "no computronium package for $platform in $dir"
want=$(awk -v f="$pkg" '$2 == f { print $1 }' "$dir/SHA256SUMS")
if command -v sha256sum >/dev/null; then
  got=$(sha256sum "$dir/$pkg" | cut -d' ' -f1)
else
  got=$(shasum -a 256 "$dir/$pkg" | cut -d' ' -f1)
fi
[ -n "$want" ] && [ "$got" = "$want" ] || die "$pkg does not match SHA256SUMS"

home="$HOME/computronium"
pidfile="$home/run/compc_service.pid"
if [ -f "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null; then die "Computronium is running: stop it first"; fi
mkdir -p "$home"
chmod 700 "$home"
rm -rf "$home/app.new"
mkdir "$home/app.new"
echo "unpacking $pkg into $home/app"
tar -xJf "$dir/$pkg" -C "$home/app.new" --strip-components=1
rm -rf "$home/app"
mv "$home/app.new" "$home/app"
exec "$home/app/bin/computronium" </dev/tty
