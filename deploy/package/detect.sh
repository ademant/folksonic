#!/bin/sh
# Machine-detected defaults for the installers (#240). Each function prints
# one suggestion. They only suggest: the installer shows them and the person
# confirms or overrides each one. Nothing here writes a file.

# detect_base_url: the machine's name, https when a Let's Encrypt certificate
# exists for it, otherwise http on the port the server will use.
detect_base_url() {
	fqdn=$(hostname -f 2>/dev/null || hostname)
	if [ -d "/etc/letsencrypt/live/$fqdn" ]; then
		echo "https://$fqdn"
	else
		echo "http://$fqdn:$(detect_port)"
	fi
}

# detect_port: 4533 unless it is taken, then the next free port.
detect_port() {
	p=4533
	while listening "$p"; do
		p=$((p + 1))
	done
	echo "$p"
}

# listening PORT succeeds when something listens on the TCP port.
listening() {
	ss -ltn 2>/dev/null | awk '{print $4}' | grep -q ":$1\$"
}

# detect_music_dirs: common library folders that exist and hold audio files.
detect_music_dirs() {
	for d in /srv/music /var/lib/music /home/*/Music /media/*/* /mnt/*; do
		[ -d "$d" ] || continue
		if find "$d" -maxdepth 4 -type f \( -iname '*.mp3' -o -iname '*.flac' \
			-o -iname '*.ogg' -o -iname '*.opus' -o -iname '*.m4a' -o -iname '*.wav' \) \
			-print -quit 2>/dev/null | grep -q .; then
			echo "$d"
		fi
	done
}

# detect_proxy: yes when a web server already listens on 80 or 443, so it
# may proxy tinysonic. The installer asks; it never assumes.
detect_proxy() {
	if listening 80 || listening 443; then echo yes; else echo no; fi
}
