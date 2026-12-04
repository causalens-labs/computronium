#!/bin/sh
# Installs the packaged PostgreSQL server and client from apt with no cluster; the postgres service (root/) runs one.
set -eu
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends postgresql postgresql-client
apt-get clean
install -d -o postgres -g postgres -m 755 /var/lib/postgresql
