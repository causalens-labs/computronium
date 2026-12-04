#!/bin/sh
# Installs a pinned azure-cli from Microsoft's signed apt repo; no credentials, workers bring a service principal at run time.
set -eu
VERSION=2.93.0
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl gnupg
mkdir -p -m 755 /etc/apt/keyrings
curl -fsSL --retry 3 https://packages.microsoft.com/keys/microsoft.asc | gpg --batch --yes --dearmor -o /etc/apt/keyrings/microsoft.gpg
chmod go+r /etc/apt/keyrings/microsoft.gpg
# Fails the build unless the keyring holds exactly Microsoft's apt signing key.
fpr="$(gpg --show-keys --with-colons /etc/apt/keyrings/microsoft.gpg | awk -F: '$1 == "pub" {p = 1; next} p && $1 == "fpr" {print $10; p = 0}')"
[ "$fpr" = BC528686B50D79E339D3721CEB3E94ADBE1229CF ] || { echo "azure: unexpected Microsoft key fingerprint: $fpr" >&2; exit 1; }
CODENAME="$(. /etc/os-release && echo "$VERSION_CODENAME")"
echo "deb [signed-by=/etc/apt/keyrings/microsoft.gpg] https://packages.microsoft.com/repos/azure-cli/ $CODENAME main" \
  > /etc/apt/sources.list.d/azure-cli.list
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "azure-cli=$VERSION-1~$CODENAME"
apt-get clean
# az sends usage telemetry to Microsoft by default.
runuser -u worker -- env HOME=/home/worker az config set core.collect_telemetry=false --only-show-errors
# Fails the image build when the install did not take, as worker.
runuser -u worker -- env HOME=/home/worker az version --query '"azure-cli"' -o tsv | grep -qx "$VERSION"
