#!/bin/bash
# Any failure fails the script, so cloud-init reports an error instead of finishing half done.
set -euxo pipefail
export DEBIAN_FRONTEND=noninteractive

# Wait for the first-boot apt runs to release the dpkg lock instead of failing on it.
apt_get() { apt-get -o DPkg::Lock::Timeout=600 "$@"; }

for attempt in 1 2 3; do
  if apt_get update -y && apt_get install -y ca-certificates curl wget; then
    break
  fi
  if [ "$attempt" = 3 ]; then
    exit 1
  fi
  sleep 20
done
