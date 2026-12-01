#!/bin/bash
# Any failure fails the script, so cloud-init reports an error instead of finishing half done.
set -euxo pipefail

# Amazon Linux 2023 provides curl through curl-minimal, which the curl package conflicts with.
packages=(ca-certificates)
command -v curl > /dev/null || packages+=(curl)
command -v wget > /dev/null || packages+=(wget)

for attempt in 1 2 3; do
  if yum update -y && yum install -y "${packages[@]}"; then
    break
  fi
  if [ "$attempt" = 3 ]; then
    exit 1
  fi
  sleep 20
done
