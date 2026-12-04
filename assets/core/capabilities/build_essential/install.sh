#!/bin/sh
# Installs Ubuntu's build-essential (gcc, g++, make, libc6-dev) so cgo, `go test -race` and native extensions build.
set -eu
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends build-essential
apt-get clean
# Fails the image build when the install did not take: compiles and links a C program as worker.
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
printf '#include <stdio.h>\nint main(void) { return puts("ok") < 0; }\n' > "$tmp/t.c"
chmod -R a+rwX "$tmp"
runuser -u worker -- gcc -o "$tmp/t" "$tmp/t.c"
runuser -u worker -- "$tmp/t"
