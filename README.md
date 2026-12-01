# meet

A private, self-hosted group-availability scheduler — find the best time for a
group to meet. **meet** is an AGPL-licensed fork of
[Timeful](https://github.com/schej-it/timeful.app), re-themed to a dark style
and adapted for single-operator use behind `meet.jackdehaan.com`.

## Source & license (AGPL-3.0)

**meet** is free software under the GNU Affero General Public License v3.0. It is
a derivative work of Timeful by schej-it. See [`LICENSE`](./LICENSE) and
[`NOTICE`](./NOTICE) for the full terms and attribution.

> Per **AGPL-3.0 §13**, the complete corresponding source of the running
> deployment is published here: **https://github.com/JackSharks05/meet**
> This link is also surfaced in the footer of the running site.

## What's different from Timeful

- **Public site is response-only.** Anyone with a poll link can mark their
  availability; nobody but the operator can create or manage events.
- **Admin is private.** Event creation, editing, summaries, and Google Calendar
  sync live on a build served only over the operator's **Tailscale** network.
- **Self-hosted data.** Backend is **Go + MongoDB in Docker** on a home server;
  the public poll/respond API is exposed through **Cloudflare Tunnel**.
- Removed billing, bots, friends, groups, contacts, analytics, and the upstream
  Listmonk/Cloud Tasks reminder system (see `NOTICE`). Invitations and manual
  follow-ups use the self-hosted SMTP queue below.

## Invitations and manual reminders

On the tailnet admin site, expand **Invite people** when creating a poll, or open
**Invite & remind** on any existing, active poll. Add comma/newline-separated
email addresses and an optional message. Mensa's Meet book also has **Invite &
remind** on each active poll, so people can be added after creation in either UI.

The poll view shows **Waiting for (N)** beneath responses. In Meet and Mensa,
**Show Waiting for to guests** shares display names on the public poll; this is
off by default. Guest projections never contain invitee emails, personal tokens,
messages, or delivery details. Unnamed invitees receive a generic display label.
Admins can add or edit display names and remove people from the waiting list.
Removal cancels queued reminders, invalidates the personal link, and keeps any
availability. Removed people can be explicitly re-invited later.

The list refreshes every 15 seconds, after a response is saved, and when the
invitation dialog changes. Email invitation links identify the recipient
automatically. Guests on a generic link can select themselves from a shared
waiting list, or enter their invited email when the list is private. Selection
is self-identification, not verified identity; it never unlocks an existing
password-protected response. The section hides once nobody is waiting.

Use **Remind pending invitees** for everyone still awaiting a response, or an
individual **Remind** / **Retry** button. Reminders are manual only. Responded
invitees, queued messages, and messages queued in the last minute are skipped.
Delivery states distinguish queued, sending, SMTP-accepted, and failed; failed or
uncertain deliveries require an explicit retry. SMTP acceptance does not prove
inbox delivery.

Personal invitation links prefill the guest's name/email and associate their
availability with the invitation. The edit password remains separate: having an
invitation link cannot unlock an existing guest's response.

The admin Go process dispatches a persistent MongoDB `eventInvitations` queue;
the public listener exposes only the opted-in display names, never the private
recipient list or invitation/reminder actions. Configure `SMTP_HOST`, `SMTP_USER`, `SMTP_PASS`, and optionally
`SMTP_PORT` (default 587), `SMTP_FROM`, `SMTP_FROM_NAME`, and `PUBLIC_BASE_URL`.
Existing poll invitees are imported without automatically sending mail. No
Google Cloud Tasks or automatic reminder schedule is used.

Run the API integration tests with a disposable MongoDB:

```bash
cd server
MEET_TEST_MONGO_URI=mongodb://127.0.0.1:37027 go test -race ./routes ./services/email ./services/invitations
```

Tests create unique databases and use fake delivery callbacks/local SMTP; they
send no real mail.

## Guest edit passwords

Guests can choose an optional edit password when first submitting availability.
By default, later edits, renames, and deletions require that password on the public API.
Passwords are stored as bcrypt hashes, never returned to clients, and kept only
in memory during an edit in the browser. Password attempts are rate limited.

If no password is set, only the admin can change the response. This also applies
to existing guest responses created before passwords were supported. Adding a
password to a request cannot claim or replace an existing response's password.
The private admin listener can edit, rename, or delete any guest without their
password and preserves password protection when editing.

On an existing poll's tailnet admin page, **Allow anonymous editing of anyone's
availability** lets anyone with its link edit any response without a password,
including responses already submitted. This is off by default. Turning it off
restores the original passwords and admin-only editing for passwordless responses.
The public page displays when this is enabled. The switch permits availability
changes only; renames and deletions retain their existing permissions. Archived
polls remain closed publicly.

The timezone selector uses an explicit light surface so its selected value,
dropdown icon, and menu remain readable on the white availability calendar.

To run the guest-password integration tests against an isolated MongoDB instance:

```bash
cd server
MEET_TEST_MONGO_URI=mongodb://127.0.0.1:37027 go test ./routes -run GuestPassword
```

The integration suite creates and removes a unique test database. Without
`MEET_TEST_MONGO_URI`, only the password-check and rate-limit unit tests run.

## Architecture (target)

```
Respondents ─► meet.jackdehaan.com (Vercel, static respond-only Vue build)
                       │ calls
                       ▼
              meet-api.jackdehaan.com ─ Cloudflare Tunnel ─► Go "public" listener ┐
                                                                                   ├─► MongoDB
Operator ─► Tailscale Serve ─► admin Vue build ─► Go "admin" listener (tailnet) ──┘   (Docker)
                                                   + Google Calendar OAuth (operator-only)
```

## Repository layout

| Path        | Description                                                        |
|-------------|--------------------------------------------------------------------|
| `frontend/` | Forked Timeful Vue 2 SPA. Builds in `public` or `admin` mode.       |
| `server/`   | Forked Timeful Go/Gin API, backed by MongoDB.                      |
| `deploy/`   | Docker Compose, Cloudflare Tunnel, Tailscale, and backup configs.  |
| `PLAN.md`   | Full architecture decisions and the phased implementation plan.    |
| `LICENSE`   | GNU AGPL-3.0 (verbatim).                                            |
| `NOTICE`    | Attribution to Timeful + summary of modifications.                 |

## Status

🚧 **Work in progress.** Phase 1 (fork + license + scaffold) is complete. See
[`PLAN.md`](./PLAN.md) for the remaining phases.

## Development

Local development requires Docker (for the Go server + MongoDB) and Node 18+
(for the Vue frontend). Detailed setup lands with `deploy/` in a later phase;
for now:

```bash
# Frontend (Vue dev server)
cd frontend && npm install && npm run serve

# Backend + DB (once deploy/ is wired up)
cd deploy && docker compose up
```

Secrets are provided via environment variables and never committed; see
`server/.env.template` and `frontend/.env.template`.
