#!/bin/sh
# Installs shadow's setuid newuidmap and newgidmap, which map worker's /etc/subuid and /etc/subgid range into a user
# namespace it makes, so worker can run jails with many ids (image owners, apt's _apt, runuser) without root on the VM.
set -eu
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends uidmap
apt-get clean
# useradd gives worker a range on most images; give it the usual first one when it has none.
grep -q '^worker:' /etc/subuid 2>/dev/null || usermod --add-subuids 165536-231071 worker
grep -q '^worker:' /etc/subgid 2>/dev/null || usermod --add-subgids 165536-231071 worker
# Fails the image build when a mapper is neither setuid root nor given cap_setuid, as then it cannot write a map.
for bin in newuidmap newgidmap; do
  path=$(command -v "$bin")
  [ -u "$path" ] || getcap "$path" 2>/dev/null | grep -q cap_set
done
