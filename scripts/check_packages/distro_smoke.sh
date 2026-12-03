#!/bin/sh
# Installs the observe-agent package for this distro from /packages, runs the binary as the
# service user, then removes the package. It runs inside a container without systemd, so it
# checks the package manager's handling of the package and its scripts, not the service.
set -eu

packages=${PACKAGES_DIR:-/packages}

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

# The package scripts call sudo and setcap, which a minimal image lacks.
if command -v apt-get >/dev/null 2>&1; then
  kind=deb
  apt-get update -qq
  apt-get install -y -qq sudo libcap2-bin >/dev/null
elif command -v zypper >/dev/null 2>&1; then
  kind=rpm
  zypper -n -q install sudo libcap-progs shadow >/dev/null
elif command -v dnf >/dev/null 2>&1; then
  kind=rpm
  dnf install -y -q sudo libcap shadow-utils >/dev/null
elif command -v apk >/dev/null 2>&1; then
  kind=apk
  apk add -q sudo libcap shadow >/dev/null
else
  fail "no known package manager"
fi

package=$(find "$packages" -name "*.$kind" | head -n 1)
[ -n "$package" ] || fail "no .$kind package under $packages"
echo "installing $package"

case $kind in
  deb) dpkg -i "$package" ;;
  rpm) rpm -i "$package" ;;
  apk) apk add --allow-untrusted "$package" ;;
esac

[ -x /usr/bin/observe-agent ] || fail "/usr/bin/observe-agent is not executable"
[ -f /etc/observe-agent/observe-agent.yaml ] || fail "the default config is missing"
getent passwd observe-agent >/dev/null || fail "the observe-agent user was not created"
version=$(/usr/bin/observe-agent version 2>&1) || fail "observe-agent version failed: $version"
echo "$version"
su -s /bin/sh observe-agent -c '/usr/bin/observe-agent version' >/dev/null ||
  fail "the observe-agent user cannot run the binary"

case $kind in
  deb) dpkg -r observe-agent ;;
  rpm) rpm -e observe-agent ;;
  apk) apk del -q observe-agent ;;
esac
[ ! -e /usr/bin/observe-agent ] || fail "the binary is still installed after removal"
echo "ok: installed, ran and removed the $kind package"
