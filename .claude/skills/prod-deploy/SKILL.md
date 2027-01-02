---
name: prod-deploy
description: Deploy tinysonic/folksonic to production at https://cloud.ademant.de/folksonic, which is the host nextcloud-ubuntu-4gb-hel1-13. Use whenever the user says "deploy", "deploy to prod", "roll out", "update the server", "install the new version", "roll back", or asks to try a new build against the production database, even if they don't name the host. Covers pre-flight checks, testing migrations on a copy of the live database, backup, install, health check, rollback and verification.
---

# Deploying to cloud.ademant.de

Production runs on the host `nextcloud-ubuntu-4gb-hel1-13`, next to Nextcloud and Navidrome. **Check `hostname` first**: the repo is also checked out on development machines, where nothing below works. If this is not the production host, say so and stop. sudo works without a password. Deploy locally with the scripts here, not with `make deploy HOST=…`: its health check waits only 15 s and its rollback restores the binary without the database, which is how a slow migration once left the old binary running on a half-migrated schema.

## Production layout

| What | Where |
|---|---|
| Binary / previous binary | `/usr/local/bin/tinysonic`, `/usr/local/bin/tinysonic.prev` |
| Config | `/etc/tinysonic/tinysonic.toml` (root:tinysonic 0640) — `127.0.0.1:4534`, `base_path = "/folksonic"`, music in `/srv/music` |
| State, DB, backups | `/var/lib/tinysonic/` (`tinysonic.db`, `covers/`, `backup-*/`, `device-code.key`). The key file is left out of the backups on purpose; losing it only cancels pending device grants |
| systemd | `tinysonic.service` + drop-ins in `tinysonic.service.d/`: `music.conf` (`SupplementaryGroups=music`, needed to read `/srv/music`), `memory.conf` (`GOMEMLIMIT=400MiB`), `oom.conf` (`OOMPolicy=continue`). `tinysonic-watch.timer` (since 2027-01-01) with a drop-in `tinysonic-watch.service.d/user.conf` that runs it as `tinysonic`, because the shipped `DynamicUser=yes` cannot reach D-Bus (#255) |
| Analysis limits | `[analysis.tools.folksentia]` has `memory_limit = "1G"` (since 2027-01-01, #252). folksentia peaks at ~860 MB for a 6-minute track and grows with length, so longer tracks fail under the limit and go through offline analysis; `GOMEMLIMIT` does not cover it |
| Proxy | Apache, `/etc/apache2/sites-enabled/000-default-le-ssl.conf`, `ProxyPass /folksonic http://127.0.0.1:4534/folksonic flushpackets=on`, plus a `<Location /folksonic>` block with `AddOutputFilterByType DEFLATE` for JSON and text types (gzip; it replaces the global type list for that path, so it must list text/html etc. too). The same vhost serves Nextcloud and `/navidrome` (port 4533) |

Never restart Apache for a tinysonic deploy; if the vhost ever needs editing, back it up, run `apache2ctl configtest` and `systemctl reload apache2`.

**The relay needs its own proxy line (#161).** The vhost must carry `ProxyPass /folksonic/api/relay/connect http://127.0.0.1:4534/folksonic/api/relay/connect upgrade=websocket` (plus its `ProxyPassReverse`) **above** the general `ProxyPass /folksonic` line, as in `deploy/apache-subpath.conf`. Without it every relay connect gets HTTP 400, and DanceSonic Studio retries with backoff. It is installed on this host (since 2026-11-22); if it ever goes missing, reinstall it with `make apache HOST=<host>` (#161). The target stages `deploy/apache-subpath.conf` and runs `remote.sh apache` on the host. That adds the two relay lines above the single `ProxyPass /folksonic` line of the HTTPS vhost, keeps a timestamped backup, enables `proxy_wstunnel`, runs `apache2ctl configtest`, and reloads. It restores the backup if configtest fails, and a second run changes nothing. The vhost defaults to `/etc/apache2/sites-enabled/000-default-le-ssl.conf`; override it with `APACHE_VHOST=…`. If the vhost has zero or several `ProxyPass /folksonic` lines, the target stops and the lines have to go in by hand.

## Steps

1. **Decide what to deploy.** Usually `main`: `git checkout main && git pull`. List what is new since the running version (`git log --oneline --no-merges <deployed>..HEAD`; the running commit is in the name of the newest `/var/lib/tinysonic/backup-*-pre-<sha>` directory). If the user wants an unmerged branch, say that production will then be ahead of `main` and that the next deploy from `main` would drop the change until it is merged.

2. **Look for schema changes and new config keys**, because they decide how risky the deploy is:
   ```bash
   git diff <deployed>..HEAD -- internal/db/ | grep "^+" | grep -iE "ALTER|CREATE|DROP|TRIGGER|UPDATE |func migrate"
   git diff <deployed>..HEAD -- internal/config/ | grep "^+.*toml:"
   ```
   A new required config key must be added to `/etc/tinysonic/tinysonic.toml` before installing. Migrations that rewrite every row (e.g. `UPDATE songs …`) can take tens of seconds on this host because each song update also rewrites the FTS index through a trigger.

   Look for changes to what the **first scan** does as well (`git diff <deployed>..HEAD -- internal/scanner/`, and the PR bodies). `copy-instance.sh` runs without a scan and with an empty music folder, so it does not show them. Tell the user before deploying if songs would disappear (with their stars), albums are joined or split, or every file is read again. See *Notes for #301 to #306* below.

3. **Analysis tools and memory.** Before a deploy that enables or changes an analysis tool (`[analysis.tools]`, `bpm`/`beats`/`key`/… assignments), run the tool once on the longest file in the library and measure its peak memory:
   ```bash
   longest=$(sudo find /srv/music -type f \( -name '*.flac' -o -name '*.mp3' -o -name '*.ogg' -o -name '*.m4a' \) -printf '%s %p\n' | sort -n | tail -1 | cut -d' ' -f2-)
   /usr/bin/time -v <tool> <args> "$longest" 2>&1 | grep -E "Maximum resident|Elapsed"
   grep MemAvailable /proc/meminfo
   ```
   Compare the peak with `MemAvailable` after Nextcloud and Navidrome are counted in. Enable heavy features one at a time, and only when the peak leaves a clear margin. Record the figures in the deploy report.

4. **Check and build.** The Makefile sets the low-memory Go flags itself (this host OOM-kills the compiler otherwise):
   ```bash
   make check && make build
   ```
   Don't deploy if anything fails.

4a. **Check the production config with the new binary.** This is read-only and needs the service user, because the config is `root:tinysonic 0640`:
   ```bash
   sudo install -m 0755 dist/tinysonic /usr/local/bin/tinysonic.check   # the service user cannot read the repo
   (cd / && sudo -u tinysonic /usr/local/bin/tinysonic.check config check -c /etc/tinysonic/tinysonic.toml)
   sudo rm /usr/local/bin/tinysonic.check
   ```
   It must print `config is valid`. A new required key found here means the config has to be edited before the restart. Plain settings can be changed with `tinysonic config set`; secrets are always edited by hand.

5. **Try the binary on a copy of the live database** whenever the diff touches `internal/db/` or `internal/users/`. It costs a minute and catches failed or slow migrations before production sees them:
   ```bash
   TMPDIR=<scratchpad> .claude/skills/prod-deploy/scripts/copy-instance.sh dist/tinysonic
   ```
   Note the reported startup time. Check what the change is about (e.g. `curl` a new page, `dist/tinysonic user list -c <dir>/c.toml`), then `kill "$(cat <dir>/pid)" && rm -rf <dir>`.

6. **Deploy:**
   ```bash
   .claude/skills/prod-deploy/scripts/deploy-local.sh dist/tinysonic
   ```
   It stops the service, copies the DB to `/var/lib/tinysonic/backup-<UTC>-pre-<sha>/`, keeps the old binary as `.prev`, installs, starts and waits up to 180 s (`WAIT=…` to change) for `/folksonic/rest/ping`. On failure it restores binary and database together and exits 1. Downtime is normally ~2 s plus migration time.

7. **Verify:** `RESTARTS_BEFORE=<NRestarts before the deploy> .claude/skills/prod-deploy/scripts/verify.sh` — all five URLs should be 200 (`/navidrome/app/` included, to show Navidrome is unaffected), the log should show `listening on` and `scan complete` without errors, the accounts should be unchanged, and the script should exit 0. It exits 1 when the service restarted since the deploy or the last result is not `success`. Read `NRestarts` before the deploy with `systemctl show tinysonic -p NRestarts --value`.

   If the deploy starts background analysis jobs, check again 30–60 minutes later: `systemctl show tinysonic -p NRestarts,Result --value`, the journal for `oom-kill`, and the `tinysonic-watch` lines (`journalctl -t tinysonic-watch`). The watcher timer (`deploy/tinysonic-watch.timer`) reports restarts and result changes every 10 minutes; it has been installed on this host since 2027-01-01. Check that it is active with `systemctl list-timers tinysonic-watch.timer` and that its last run succeeded with `systemctl show tinysonic-watch.service -p Result`.

8. **Report** what was deployed (commit), downtime, the backup directory, and anything not verified. Old `backup-*` directories are kept (about 70 MB each, on a disk with little free space); check `df -h /` and mention them so the user can prune. Until #256 prunes them automatically, remove old ones only after the user confirms the list, and keep at least the newest three (on 2027-01-01 six were removed, leaving three).

## Notes for #301 to #306

Remove this section once production runs a build with #306.

- **#301**: the next scan removes songs in hidden folders (name starting with a dot) and MP4 videos, with their stars. Count the files behind a dot beforehand: `sudo find /srv/music -path '*/.*' -type f | wc -l`. To keep them, set `scan_hidden = true`. The old binary does not know that key and would not start with it, so set it right before the deploy and don't restart the service in between.
- **#302**: the first scan reads every file again, and some albums are joined or split. Expect load on the host until `scan complete`.
- **#305**: the transcode cache is off unless `cache_max_mb` is set under `[transcoding]`. Then set `cache_dir` to an absolute path under `/var/lib/tinysonic`, the only place the unit may write: a relative path resolves from the config's directory, `/etc/tinysonic`. Check the free disk space first.
- **#306**: merging duplicates can only be undone from a database backup, and restoring one loses everything users did since.

## Importing offline analysis results

`tinysonic analysis import` checks every result against the file in `/srv/music`, and the service reads that folder only through `SupplementaryGroups=music` in its drop-in. `sudo -u tinysonic` does **not** pass that group on: the import then reports the files in the artist folders as `unreadable` and stops within the first few dozen lines (#120; before that fix, it silently skipped them as `stale`). Run it with the service's groups, back up first, and dry-run before storing:

```bash
cd /tmp
ts() { sudo setpriv --reuid=tinysonic --regid=tinysonic --groups=tinysonic,music env HOME=/var/lib/tinysonic /usr/local/bin/tinysonic "$@"; }
ts analysis import -c /etc/tinysonic/tinysonic.toml -dry-run <results.jsonl>   # same counts as the real import (#119)
B=/var/lib/tinysonic/backup-$(date -u +%Y%m%d-%H%M%S)-pre-import
sudo systemctl stop tinysonic && sudo install -d -o tinysonic -g tinysonic -m 0700 $B && sudo sh -c "cp -p /var/lib/tinysonic/tinysonic.db* $B/"
ts analysis import -c /etc/tinysonic/tinysonic.toml <results.jsonl>
sudo systemctl start tinysonic
```

The results file must be readable by `tinysonic` (e.g. in `/srv/music`, group `music`). Report the stored, changed and skipped counts, the `changed values:` line, and the backup directory. Stopping the service keeps the backup consistent; the import itself also works against a running server.

## Rolling back by hand

An unknown config key stops the start. Take keys that the old binary does not know out of `/etc/tinysonic/tinysonic.toml` first; this also applies when `deploy-local.sh` rolls back by itself.

Only binary and database together are a consistent rollback:
```bash
sudo systemctl stop tinysonic
sudo install -m 0755 /usr/local/bin/tinysonic.prev /usr/local/bin/tinysonic
sudo rm -f /var/lib/tinysonic/tinysonic.db /var/lib/tinysonic/tinysonic.db-wal /var/lib/tinysonic/tinysonic.db-shm
sudo cp -p /var/lib/tinysonic/backup-<…>/* /var/lib/tinysonic/
sudo systemctl start tinysonic
```
Restoring the database discards accounts, invites, playlists and stars created since the backup. Check first (`tinysonic user list`, `invite list`) and tell the user what would be lost before doing it.

## Known noise

Before #59, every start and CLI call warned that the config "holds a password" and is readable by others. It was a false positive (no password in the file; 0640 root:tinysonic is intended). Since #59 the warning appears only when the config holds `password` or `oidc.client_secret`.

On the copy that `copy-instance.sh` starts, two warnings are expected and harmless, because it listens on `127.0.0.1` without a proxy: `require_https is on but trusted_proxies is empty` and `passkeys disabled: … 'RPID' is not a valid domain string`. Production lists `trusted_proxies` and has a real domain.
