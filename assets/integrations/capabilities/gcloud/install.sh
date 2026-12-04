#!/bin/sh
# Installs a pinned google-cloud-cli from Google's signed apt repo and Ubuntu's numpy for IAP tunnels; no credentials, workers bring a key at run time.
set -eu
VERSION=594.0.0
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates curl gnupg
mkdir -p -m 755 /etc/apt/keyrings
curl -fsSL --retry 3 https://packages.cloud.google.com/apt/doc/apt-key.gpg | gpg --batch --yes --dearmor -o /etc/apt/keyrings/google-cloud.gpg
chmod go+r /etc/apt/keyrings/google-cloud.gpg
echo "deb [signed-by=/etc/apt/keyrings/google-cloud.gpg] https://packages.cloud.google.com/apt cloud-sdk main" \
  > /etc/apt/sources.list.d/google-cloud-sdk.list
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "google-cloud-cli=$VERSION-0" python3-numpy
apt-get clean
# Fails the image build when the install did not take, as worker with root/etc/profile.d/gcloud.sh's env.
. /etc/profile.d/gcloud.sh
runuser -u worker -- env HOME=/home/worker CLOUDSDK_PYTHON="$CLOUDSDK_PYTHON" CLOUDSDK_PYTHON_SITEPACKAGES=1 gcloud --version | grep -qx "Google Cloud SDK $VERSION"
runuser -u worker -- /usr/bin/python3 -c 'import numpy'
