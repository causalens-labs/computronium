#!/bin/sh
# Installs Cloudflare's cf and wrangler CLIs from npm (wrangler at its latest as of the cf pin), and the cf-cli skill from cloudflare/skills at a pinned, sha256-checked commit.
set -eu
CF_VERSION=1.0.0-rc.7
WRANGLER_VERSION=4.171.0
SKILLS_COMMIT=47dfc2ce969bf62acf8bc231198ade4bb02712e0
SKILLS_SHA256=2b82ea1cecb97d3e60b30c5c4e3d8d259f5f97cc02e711a492fdb7c054b1f745
command -v npm >/dev/null || { echo "cloudflare: needs npm, pin platform:node before it" >&2; exit 1; }
npm install --global --ignore-scripts "cf@$CF_VERSION" "wrangler@$WRANGLER_VERSION"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/skills.tar.gz" "https://codeload.github.com/cloudflare/skills/tar.gz/$SKILLS_COMMIT"
echo "$SKILLS_SHA256  $tmp/skills.tar.gz" | sha256sum -c -
mkdir -p /usr/share/cloudflare/skills
tar -xzf "$tmp/skills.tar.gz" -C /usr/share/cloudflare/skills --strip-components 2 --no-same-owner "skills-$SKILLS_COMMIT/skills/cf-cli"
tar -xzf "$tmp/skills.tar.gz" -C /usr/share/cloudflare/skills/cf-cli --strip-components 1 --no-same-owner "skills-$SKILLS_COMMIT/LICENSE"
# cf and wrangler send usage telemetry to Cloudflare by default.
runuser -u worker -- env HOME=/home/worker cf cli telemetry disable
runuser -u worker -- env HOME=/home/worker wrangler telemetry disable
# Fails the image build when the install did not take, as worker.
[ "$(runuser -u worker -- env HOME=/home/worker timeout 60 cf --version)" = "$CF_VERSION" ]
[ "$(runuser -u worker -- env HOME=/home/worker timeout 60 wrangler --version)" = "$WRANGLER_VERSION" ]
test -f /usr/share/cloudflare/skills/cf-cli/SKILL.md
