#!/bin/sh
# Installs tinysonic from the release tarball on any systemd Linux, without a
# package manager. Run it as root from the unpacked directory:
#   sudo ./install.sh
#
# On a terminal it asks for the music folders, the public address, the port
# and whether a reverse proxy forwards to it. Each question shows a detected
# default in brackets; Enter accepts it. For a scripted install, set
# TINYSONIC_MUSIC_DIRS (comma-separated), TINYSONIC_BASE_URL, TINYSONIC_PORT
# and TINYSONIC_PROXY (yes or no). Without a terminal and without those
# variables it keeps the packaged template and you edit it afterwards. An
# existing config is never replaced.
set -eu

if [ "$(id -u)" -ne 0 ]; then
	echo "install.sh must run as root" >&2
	exit 1
fi
here=$(cd "$(dirname "$0")" && pwd)
. "$here/detect.sh"
. "$here/render.sh"

install -m 0755 "$here/tinysonic" /usr/bin/tinysonic
install -m 0644 "$here/tinysonic.service" /lib/systemd/system/tinysonic.service
install -d -m 0750 /etc/tinysonic

# ask QUESTION DEFAULT: prints the answer, or the default on Enter.
ask() {
	printf '%s [%s]: ' "$1" "$2" >&2
	read -r answer || answer=""
	if [ -n "$answer" ]; then echo "$answer"; else echo "$2"; fi
}

config=/etc/tinysonic/tinysonic.toml
if [ -e "$config" ]; then
	echo "keeping existing $config"
elif [ -n "${TINYSONIC_MUSIC_DIRS:-}" ] || [ -t 0 ]; then
	if [ -n "${TINYSONIC_MUSIC_DIRS:-}" ]; then
		music=$(printf '%s' "$TINYSONIC_MUSIC_DIRS" | tr ',' '\n' | sed 's/^ *//; s/ *$//')
		base=${TINYSONIC_BASE_URL:-$(detect_base_url)}
		port=${TINYSONIC_PORT:-$(detect_port)}
		proxy=${TINYSONIC_PROXY:-$(detect_proxy)}
	else
		default_music=$(detect_music_dirs | paste -sd, -)
		music=$(ask "Music folders, comma-separated" "$default_music" | tr ',' '\n' | sed 's/^ *//; s/ *$//')
		base=$(ask "Public address" "$(detect_base_url)")
		port=$(ask "Port" "$(detect_port)")
		proxy=$(ask "Behind a reverse proxy on this machine? (yes/no)" "$(detect_proxy)")
	fi
	tmp=$(mktemp)
	TEMPLATE="$here/tinysonic.toml" render_config "$tmp" "$music" "$base" "$port" "$proxy"
	if /usr/bin/tinysonic config check -c "$tmp" >/dev/null 2>&1; then
		install -m 0640 -o root -g tinysonic "$tmp" "$config" 2>/dev/null || install -m 0640 "$tmp" "$config"
		echo "wrote $config"
	else
		echo "the answers did not form a valid config; the template is kept instead" >&2
		install -m 0640 "$here/tinysonic.toml" "$config"
	fi
	rm -f "$tmp"
else
	install -m 0640 "$here/tinysonic.toml" "$config"
	echo "installed the template as $config; edit it, then run: tinysonic config check -c $config"
fi
sh "$here/postinstall.sh"
