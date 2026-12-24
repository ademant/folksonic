#!/bin/sh
# Runs after the package is unpacked, and from install.sh. Idempotent.
# It creates the service user and state directory, fixes the config's owner
# and mode, and reloads systemd. It does not start or enable the service: the
# config must be set first.
set -e

NAME=tinysonic
CONF_DIR=/etc/$NAME
CONFIG=$CONF_DIR/$NAME.toml
STATE_DIR=/var/lib/$NAME

if ! getent passwd "$NAME" >/dev/null; then
	useradd --system --home-dir "$STATE_DIR" --shell /usr/sbin/nologin "$NAME"
fi
install -d -m 0750 -o root -g "$NAME" "$CONF_DIR"
if [ -e "$CONFIG" ]; then
	chown root:"$NAME" "$CONFIG"
	chmod 0640 "$CONFIG"
fi
install -d -m 0750 -o "$NAME" -g "$NAME" "$STATE_DIR"

if command -v systemctl >/dev/null 2>&1; then
	systemctl daemon-reload || true
fi

cat <<MSG
tinysonic is installed.
  1. Edit $CONFIG (music_dirs and base_url at least).
  2. Check it:  tinysonic config check -c $CONFIG
  3. Create the first account:
       sudo -u $NAME tinysonic user add --librarian -c $CONFIG <name>
  4. Start it:  systemctl enable --now $NAME
MSG
