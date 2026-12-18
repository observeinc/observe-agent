#!/bin/bash
# Any failure fails the script, so cloud-init reports an error instead of finishing without Docker.
set -euxo pipefail
export DEBIAN_FRONTEND=noninteractive

# Wait for the first-boot apt runs to release the dpkg lock instead of failing on it.
apt_get() { apt-get -o DPkg::Lock::Timeout=600 "$@"; }

# Runs its arguments up to 3 times, 20 s apart.
retry() {
  for attempt in 1 2 3; do
    if "$@"; then
      return 0
    fi
    if [ "$attempt" = 3 ]; then
      return 1
    fi
    sleep 20
  done
}

retry apt_get update -y
retry apt_get install -y ca-certificates curl wget

install -m 0755 -d /etc/apt/keyrings
curl -fsSL --retry 5 https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
chmod a+r /etc/apt/keyrings/docker.asc

# Add the repository to Apt sources:
echo \
  "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu \
  $(. /etc/os-release && echo "$VERSION_CODENAME") stable" > /etc/apt/sources.list.d/docker.list

retry apt_get update -y
retry apt_get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin

systemctl enable --now docker
usermod -a -G docker ubuntu
