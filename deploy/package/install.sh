#!/bin/sh
# Installs tinysonic from the release tarball on any systemd Linux, without a
# package manager. Run it as root from the unpacked directory:
#   sudo ./install.sh
# It installs the same files and runs the same postinstall step as the .deb
# and .rpm packages. An existing config is kept.
set -eu

if [ "$(id -u)" -ne 0 ]; then
	echo "install.sh must run as root" >&2
	exit 1
fi
here=$(cd "$(dirname "$0")" && pwd)

install -m 0755 "$here/tinysonic" /usr/bin/tinysonic
install -m 0644 "$here/tinysonic.service" /lib/systemd/system/tinysonic.service
install -d -m 0750 /etc/tinysonic
if [ ! -e /etc/tinysonic/tinysonic.toml ]; then
	install -m 0640 "$here/tinysonic.toml" /etc/tinysonic/tinysonic.toml
	echo "installed /etc/tinysonic/tinysonic.toml (new)"
else
	echo "keeping existing /etc/tinysonic/tinysonic.toml"
fi
sh "$here/postinstall.sh"
