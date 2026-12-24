#!/bin/sh
# render_config OUT MUSIC_DIRS BASE_URL PORT PROXY
#
# Writes a config to OUT from the packaged template, which the caller names
# in $TEMPLATE. MUSIC_DIRS is one folder per line. PROXY is
# yes when a reverse proxy on this machine forwards to the server; then the
# server listens on 127.0.0.1 and trusts that address. The result is checked
# with the server's own loader before anything installs it.
render_config() {
	out=$1 music=$2 base_url=$3 port=$4 proxy=$5
	tpl=${TEMPLATE:?render_config needs TEMPLATE set to the packaged config}
	dirs=$(printf '%s\n' "$music" | awk 'NF { printf "%s\"%s\"", (n++ ? ", " : ""), $0 }')
	awk -v dirs="$dirs" -v base="$base_url" -v port="$port" -v proxy="$proxy" '
		/^# tinysonic-template$/ { next }
		/^music_dirs = / { print "music_dirs = [" dirs "]"; next }
		/^base_url = /   { print "base_url = \"" base "\""; next }
		/^port = /       { print "port = " port; next }
		/^host = / && proxy == "yes" { print "host = \"127.0.0.1\""; print "trusted_proxies = [\"127.0.0.1\", \"::1\"]"; next }
		{ print }
	' "$tpl" > "$out"
}

# check_config BINARY CONFIG: the server's own strict check. Prints its output.
check_config() {
	"$1" config check -c "$2"
}
