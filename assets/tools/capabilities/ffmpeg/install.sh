#!/bin/sh
# Installs ffmpeg and ffprobe from Ubuntu 24.04's apt, which holds upstream 6.1.1 and gets Ubuntu's security fixes.
set -eu
VERSION=6.1.1
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ffmpeg
apt-get clean
# Fails the image build when the install did not take, as worker.
runuser -u worker -- ffmpeg -hide_banner -version | grep -q "^ffmpeg version $VERSION-"
runuser -u worker -- ffprobe -hide_banner -version | grep -q "^ffprobe version $VERSION-"
