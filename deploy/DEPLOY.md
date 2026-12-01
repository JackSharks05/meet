# Deploying meet — Phase 5 (public site)

The public site is a **static respond-only frontend on Vercel** that calls the
**home server's poll/respond API through a Cloudflare Tunnel**. The admin side
(create/summary) is Phase 6 (Tailscale) and is intentionally not exposed here.

```
Respondents ─► meet.jackdehaan.com (Vercel static)  ──calls──►  meet-api.jackdehaan.com
                                                                  └ Cloudflare Tunnel ─► localhost:3002 (MODE=public Go listener)
```

Prereqs: the `meet` repo pushed to GitHub, DNS for `jackdehaan.com` on Cloudflare,
a Vercel account, and the Docker stack from this folder running on the Arch server.

---

## 1. Backend up on the Arch server

```bash
cd deploy
cp .env.template .env      # fill in SESSION_SECRET (openssl rand -base64 48), etc.
# IMPORTANT for prod: set PUBLIC_CORS_ORIGINS=https://meet.jackdehaan.com
docker compose up -d --build
# server-public is now on 127.0.0.1:3002 (not exposed to the internet directly)
```

## 2. Cloudflare Tunnel → public API

Install `cloudflared` on the server, then:

```bash
cloudflared tunnel login
cloudflared tunnel create meet
cloudflared tunnel route dns meet meet-api.jackdehaan.com
# copy the printed <TUNNEL_ID>.json into deploy/cloudflared/ and set <TUNNEL_ID> in config.yml
cloudflared tunnel --config deploy/cloudflared/config.yml run     # test it
```

`config.yml` routes `meet-api.jackdehaan.com → http://localhost:3002` only.
Make it permanent with the systemd unit in Phase 9.

Verify: `curl https://meet-api.jackdehaan.com/api/auth/status` → `{"error":"not-signed-in"}`.

## 3. Frontend on Vercel

- Import `JackSharks05/meet` into Vercel; set **Root Directory = `frontend`**
  (Vercel reads `frontend/vercel.json` for the SPA rewrites).
- **Environment variables:**
  - `VUE_APP_API_URL = https://meet-api.jackdehaan.com/api`
  - leave **`VUE_APP_ADMIN` unset** → public, respond-only build (no create UI).
- Deploy, then add the custom domain **`meet.jackdehaan.com`**.

## 4. Verify end to end

- `https://meet.jackdehaan.com/` → dark booking landing.
- `https://meet.jackdehaan.com/e/<id>` → poll loads (data via the tunnel; CORS allows the Vercel origin).
- Submitting availability works; there is **no create-event UI** (operator-only).

## Notes
- Keep `PUBLIC_CORS_ORIGINS` = the exact Vercel origin (`https://meet.jackdehaan.com`).
- The home server must be up for live poll data; Vercel still serves the page if it blips.
- Phase 6 wires the **admin** build over Tailscale Serve (below).

---

# Phase 6 — admin site (Tailscale, operator-only)

The `admin-web` container (Caddy) serves the **admin build** (create/summary UI)
and proxies `/api` **same-origin** to the `server-admin` listener — so sessions
work with no CORS. It listens on `127.0.0.1:8081`; you expose it to your own
devices with Tailscale Serve. It is never tunneled to the public internet.

```
You (any device on the tailnet) ─► tailscale serve ─► 127.0.0.1:8081 (Caddy)
                                                         ├ /        → admin SPA (create UI)
                                                         └ /api/*   → server-admin (Go)
```

### Steps (on the Arch server)

```bash
cd deploy
# 1) Lock sign-in to your account (operator allowlist) in deploy/.env:
#      ADMIN_EMAILS=you@gmail.com
docker compose up -d --build        # brings up admin-web on 127.0.0.1:8081

# 2) Expose it to your tailnet (HTTPS, tailnet-only):
tailscale serve --bg 8081
#   → reachable at https://<machine>.<tailnet>.ts.net  (syntax varies by version;
#     older: `tailscale serve https / http://127.0.0.1:8081`)
```

Verify (from a tailnet device): the page loads the **create UI**, and
`/api/auth/status` returns `{"error":"not-signed-in"}`.

### Important
- **Creating events needs Google sign-in** → that's **Phase 7 (OAuth)**. Until
  then the admin UI loads and you can navigate, but sign-in / create won't work
  (the API enforces `AuthRequired` + the `ADMIN_EMAILS` allowlist).
- Optionally add a link to `https://<machine>.<tailnet>.ts.net` from the **Mensa**
  dashboard; longer-term the create UI moves into Mensa.
- The public tunnel (Phase 5) only exposes `server-public`; `admin-web` /
  `server-admin` are never in the Cloudflare ingress.

---

# Guest edit passwords (2026-11-27)

The anonymous availability editing switch (2026-12-01) requires rebuilding both
API listeners and the admin frontend on jerver, plus deploying the public
frontend. No migration or environment change is needed; it defaults to off.
After rollout, open a poll on the tailnet admin site and use **Allow anonymous
editing of anyone's availability** above the calendar.

This change needs both Go listeners and both frontend builds. Update the API
first so the new frontend can verify passwords before opening an edit:

```bash
cd ~/meet/deploy
docker compose up -d --build server-public server-admin
docker compose up -d --build admin-web
```

Then deploy the public frontend to Vercel. No new secrets are needed.

MongoDB creates a unique index, `event_response_identity`, on `(eventId, userId)`
at startup to prevent concurrent first submissions from creating conflicting
guest identities. If older data contains duplicate identities, resolve those
duplicates before rollout; MongoDB will report a duplicate-key error rather
than starting with ambiguous password ownership.

Responses without a password, including existing responses, are admin-only for
edits. Admin edits preserve the guest's existing password. The admin listener
must remain private because it intentionally bypasses guest passwords.

# Invitations and manual follow-ups (2026-11-27)

Roll out the Go API before the new clients. Rebuild both API listeners and the
admin web container with the commands above, deploy the public Vue build to
Vercel, then rebuild/sync Mensa. Mensa needs the new `/api/meet/events/[id]/invites`
and `/reminders` routes as well as its updated Meet widget; its `MEET_API_URL`
must point to the private Go listener (`http://localhost:3003/api` by default).
For guest-visible waiting lists, include Mensa's `/waiting-for` and
`/invites/[invitationId]` routes too. Rebuild both Go listeners, both Vue builds,
and Mensa. No new secrets or manual migration are required. Existing polls keep
their waiting lists private until the operator enables sharing. Public poll and
response APIs now omit collected email addresses; the admin API retains them.

The admin process sends queued invitations using the existing `SMTP_*` settings.
Check `SMTP_HOST`, `SMTP_USER`, `SMTP_PASS`, `SMTP_PORT` (587 by default), and
`SMTP_FROM`. `PUBLIC_BASE_URL` must be the public poll site, normally
`https://meet.jackdehaan.com`, because personal links are emailed to guests.
Missing SMTP configuration is shown in both UIs and blocks new email requests.

MongoDB creates `eventInvitations` with a unique `(eventId, email)` index and a
queue index at startup. Keep this collection in the normal full-database backup.
Old event invitees are imported on demand without sending mail. New invitations
are queued after the poll exists; the admin process drains the queue across
restarts. Delivery failures and interrupted sends are shown as failed, requiring
an operator retry. No automatic follow-up schedule runs: reminders are sent only
when the operator presses a button. These controls must stay tailnet-only.

# Phase 9 — reliability (autostart + backups)

Goal: the whole stack comes back after a reboot with no manual steps, and the
poll data is backed up off the box.

## 1. Everything starts on boot

### Shared tailnet hostname (routing restored 2026-11-23)

On `jerver`, Meet admin owns the default HTTPS root. Norma's speed-test endpoint
uses a separate HTTPS port so configuring it cannot replace Meet's root handler:

| URL | Local target |
| --- | --- |
| `https://jerver-red.tail5e8485.ts.net/` | Meet admin, `http://127.0.0.1:8081` |
| `https://jerver-red.tail5e8485.ts.net:8443/` | Norma speed endpoint, `http://127.0.0.1:8099` |

Both are tailnet-only. Restore these persistent mappings with:

```bash
tailscale serve --bg --https=8443 http://127.0.0.1:8099
tailscale serve --bg --https=443 http://127.0.0.1:8081
```

In Norma's Network settings, set **Your own server** to
`https://jerver-red.tail5e8485.ts.net:8443`. Do not serve Norma on the default
HTTPS root: that replaces Meet's mapping. Mensa continues to run on port `3000`.

### Boot services

```bash
# Docker daemon itself (containers use restart: unless-stopped, but Docker must run)
sudo systemctl enable --now docker

# meet compose stack as a unit. It clears stopped/dead containers before `up`
# (a hard power-off leaves containers "Dead", which `up -d` won't recover) and
# retries a few times for transient docker-not-ready races.
sudo cp ~/meet/deploy/systemd/meet.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now meet.service

# Cloudflare Tunnel (this is the shared home tunnel that also serves the mensa
# shortener + meet-api ingress) — confirm it's enabled:
systemctl is-enabled cloudflared || sudo systemctl enable --now cloudflared
```

> ⚠️ **Never** add `-v` to `docker compose rm`/`down` anywhere. That deletes named
> volumes, and `deploy_meet-mongo-data` is the **only** copy of your data.

**Tailscale Serve** (admin-web) persists across reboots because `--bg` writes the
serve config, which `tailscaled` restores on start. Verify after a reboot with
`tailscale serve status`; if it's ever empty, re-run `sudo tailscale serve --bg 8081`.

Quick reboot test: `sudo reboot`, then from a tailnet device check
`https://meet.jackdehaan.com/e/<id>` (public) and
`https://<machine>.<tailnet>.ts.net` (admin) both load.

## 2. MongoDB backups

`backup-mongo.sh` streams a gzipped `mongodump` out of the container, **verifies
it** (non-empty *and* `gzip -t` passes — a failed `mongodump` no longer leaves an
empty archive behind), backs up `deploy/.env`, prunes old files, writes a
`last-success` heartbeat, and can copy offsite via rclone. A systemd timer runs
it daily (`Persistent=true`, so a run missed while the box was off happens at
next boot).

```bash
# One-off (writes to /home/jdh/meet-backups by default):
~/meet/deploy/backup-mongo.sh

# Schedule it daily at 03:30 (+ the OnFailure alert unit):
sudo cp ~/meet/deploy/systemd/meet-backup.service \
        ~/meet/deploy/systemd/meet-backup-failed.service \
        ~/meet/deploy/systemd/meet-backup.timer /etc/systemd/system/
#   → set MEET_BACKUP_RCLONE_REMOTE / GPG passphrase / KEEP_DAYS in meet-backup.service first
sudo systemctl daemon-reload
sudo systemctl enable --now meet-backup.timer
systemctl list-timers meet-backup.timer     # confirm next run
```

### Config + offsite — do this before leaving it unattended

- **Config (`.env`) is part of the backup.** The Mongo dump alone can't restore a
  working service — the secrets live in `deploy/.env`. The script copies it too:
  - By default, a **local plaintext** copy (`meet-env-<stamp>.env`, `0600`) that is
    **never** pushed offsite.
  - Set `MEET_BACKUP_GPG_PASSPHRASE` (in `meet-backup.service`) to instead write an
    **encrypted** `.env.gpg` that *is* eligible for the offsite copy. Store that
    passphrase somewhere other than this server (a password manager).
- **Offsite remote (do it):** local backups don't survive the disk/house they live
  in dying. `rclone config` a remote (e.g. Google Drive as `gdrive`), then set
  `Environment=MEET_BACKUP_RCLONE_REMOTE=gdrive:meet-backups` in `meet-backup.service`.

### Is it actually working? (not just "did it run")

```bash
journalctl -u meet-backup -n 20            # every run logs; look for "backup OK"
cat /home/jdh/meet-backups/last-success    # epoch of last VERIFIED backup
# alert if that's stale, e.g.:
test $(( $(date +%s) - $(cat /home/jdh/meet-backups/last-success) )) -lt 172800 \
  && echo "backup fresh" || echo "backup STALE (>2 days)"
```
A failed backup marks the unit `failed` (`systemctl --failed`) and logs a
high-priority line via `meet-backup-failed.service` (`journalctl -p err`).

### Restoring (real recovery)

```bash
cd ~/meet/deploy
# 1) config first — you need the secrets to bring the stack up:
#    plaintext:  cp /home/jdh/meet-backups/meet-env-<stamp>.env .env
#    encrypted:  gpg -d /path/meet-env-<stamp>.env.gpg > .env   (then chmod 600 .env)
docker compose up -d
# 2) then the data (this WIPES the live meet DB and replaces it):
docker compose exec -T mongo mongorestore --archive --gzip --drop \
  < /home/jdh/meet-backups/meet-YYYYMMDD-HHMMSS.archive.gz
```

### Prove a restore works (drill — do this once, then periodically)

An untested backup isn't a backup. Restore into a **scratch** DB, without `--drop`,
remapped so it never touches live data:

```bash
cd ~/meet/deploy
docker compose exec -T mongo mongorestore --archive --gzip \
  --nsFrom 'meet.*' --nsTo 'meet_restoretest.*' \
  < /home/jdh/meet-backups/meet-YYYYMMDD-HHMMSS.archive.gz
docker compose exec -T mongo mongosh --quiet --eval \
  'db.getSiblingDB("meet_restoretest").getCollectionNames()'   # should list events, eventResponses, …
docker compose exec -T mongo mongosh --quiet --eval \
  'db.getSiblingDB("meet_restoretest").dropDatabase()'          # clean up
```

## 3. Housekeeping

Container recreation leaves anonymous (bare-hash) volumes behind. Inspect before
removing anything, and only prune **with meet running** so the named data volume
`deploy_meet-mongo-data` is held and can't be swept:

```bash
docker volume ls                       # deploy_meet-mongo-data must be present
docker volume ls -f dangling=true      # candidates (anonymous leftovers)
docker compose up -d                   # ensure meet is up FIRST
docker volume prune                    # removes only dangling volumes
```

> If `mongodump`/`mongorestore` aren't found in the container, the official
> `mongo:7` image ships the tools — otherwise install the MongoDB Database Tools.
