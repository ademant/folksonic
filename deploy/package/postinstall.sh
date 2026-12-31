#!/bin/sh
# Runs after the package is unpacked, and from install.sh. Idempotent.
# It creates the service user and state directory, fixes the config's owner
# and mode, and reloads systemd. On a first .deb install it asks the
# questions through debconf, with machine-detected defaults. It never starts
# or enables the service.
set -e

NAME=tinysonic
LIB_DIR=/usr/lib/$NAME
CONF_DIR=/etc/$NAME
CONFIG=$CONF_DIR/$NAME.toml
STATE_DIR=/var/lib/$NAME

if ! getent passwd "$NAME" >/dev/null; then
	useradd --system --home-dir "$STATE_DIR" --shell /usr/sbin/nologin "$NAME"
fi
install -d -m 0750 -o root -g "$NAME" "$CONF_DIR"
install -d -m 0750 -o "$NAME" -g "$NAME" "$STATE_DIR"

# debian_configure asks the four questions and writes the config from the
# answers. Only a config that is still the packaged template is replaced.
debian_configure() {
	. /usr/share/debconf/confmodule
	. "$LIB_DIR/detect.sh"
	. "$LIB_DIR/render.sh"

	db_set tinysonic/music_dirs "$(detect_music_dirs | paste -sd, -)"
	db_set tinysonic/base_url "$(detect_base_url)"
	db_set tinysonic/port "$(detect_port)"
	if [ "$(detect_proxy)" = yes ]; then db_set tinysonic/proxy true; fi
	for q in music_dirs base_url port proxy; do
		db_input high "tinysonic/$q" || true
	done
	db_go || true
	db_get tinysonic/music_dirs; music=$RET
	db_get tinysonic/base_url; base=$RET
	db_get tinysonic/port; port=$RET
	db_get tinysonic/proxy; proxy=$RET
	case "$proxy" in true) proxy=yes ;; *) proxy=no ;; esac

	dirs=$(printf '%s\n' "$music" | tr ',' '\n' | sed 's/^ *//; s/ *$//' | grep -v '^$' || true)
	tmp=$(mktemp)
	TEMPLATE=$CONFIG render_config "$tmp" "$dirs" "$base" "$port" "$proxy"
	if /usr/bin/$NAME config check -c "$tmp" >/dev/null 2>&1; then
		install -m 0640 -o root -g "$NAME" "$tmp" "$CONFIG"
		echo "wrote $CONFIG from your answers"
	else
		echo "your answers did not form a valid config; $CONFIG is still the template" >&2
		echo "run: /usr/bin/$NAME config check -c $CONFIG" >&2
	fi
	rm -f "$tmp"
}

if [ "${1:-}" = configure ] && [ -z "${2:-}" ] && [ -r /usr/share/debconf/confmodule ] \
	&& [ -e "$CONFIG" ] && grep -q '^# tinysonic-template$' "$CONFIG"; then
	debian_configure
fi

if [ -e "$CONFIG" ]; then
	chown root:"$NAME" "$CONFIG"
	chmod 0640 "$CONFIG"
fi

if command -v systemctl >/dev/null 2>&1; then
	systemctl daemon-reload || true
fi

cat <<MSG
tinysonic is installed.
  1. Check the config:  $NAME config check -c $CONFIG
     (edit it first if it still holds the template)
  2. Create the first account:
       sudo -u $NAME $NAME user add --librarian -c $CONFIG <name>
  3. Start it:  systemctl enable --now $NAME
MSG
