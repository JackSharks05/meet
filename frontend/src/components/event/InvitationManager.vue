<!-- Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE. -->
<template>
  <v-dialog :value="value" @input="$emit('input', $event)" max-width="700" scrollable>
    <v-card>
      <v-card-title>
        Invite &amp; remind<v-spacer />
        <v-btn icon aria-label="Close invitations" @click="$emit('input', false)"><v-icon>mdi-close</v-icon></v-btn>
      </v-card-title>
      <v-card-text>
        <v-alert v-if="error" type="error" dense>{{ error }}</v-alert>
        <v-alert v-if="notice" type="info" dense>{{ notice }}</v-alert>
        <v-alert v-if="mailConfigured === false" type="warning" dense>Email delivery is not configured on the server.</v-alert>
        <v-checkbox :input-value="showWaitingFor" :disabled="busy || !loaded" label="Show Waiting for to guests" hint="Guests see display names only. Email addresses stay private." persistent-hint @change="setVisibility" />
        <p class="tw-mt-5">Add people at any time. Each new invitee receives a link to this poll.</p>
        <v-textarea v-model="addresses" label="Email addresses" hint="Separate addresses with commas or new lines." persistent-hint outlined rows="2" />
        <v-text-field v-for="email in newEmails" :key="email" v-model="names[email]" :label="`Name for ${email} (optional)`" maxlength="200" outlined dense />
        <v-textarea v-model="message" label="Personal message (optional)" outlined rows="2" counter="5000" />
        <v-btn color="primary" :loading="busy" :disabled="busy || !newEmails.length || !mailConfigured" @click="add">Invite new people</v-btn>
        <v-divider class="tw-my-5" />
        <div class="tw-mb-3 tw-flex tw-flex-wrap tw-items-center tw-gap-2">
          <strong>Invitees ({{ list.length }})</strong><v-spacer />
          <v-btn small text :disabled="busy" @click="load">Refresh</v-btn>
          <v-btn small outlined :disabled="busy || !pendingCount || !mailConfigured" @click="remind()">Remind pending invitees</v-btn>
        </div>
        <p class="tw-text-xs">Reminders skip people who have responded and messages queued or sent in the last minute. Removing someone stops pending reminders and keeps their availability.</p>
        <p v-if="!list.length && !loading">No invitees yet.</p>
        <div v-for="invite in list" :key="invite.id" class="tw-mb-4">
          <div class="tw-break-all">{{ invite.email }}</div>
          <v-text-field :value="invite.greetingName" :label="`Display name for ${invite.email}`" :disabled="busy" maxlength="200" outlined dense hide-details class="tw-my-2" @change="name => saveName(invite, name)" />
          <div class="tw-text-xs tw-opacity-70">{{ status(invite) }}<span v-if="invite.lastSentAt"> · Last sent {{ new Date(invite.lastSentAt).toLocaleString() }}</span></div>
          <div v-if="invite.error && !invite.responded" class="tw-text-xs error--text">{{ invite.error }}</div>
          <div v-if="!invite.responded" class="tw-flex tw-flex-wrap tw-gap-2">
            <v-btn small text :aria-label="`Remind ${invite.email}`" :disabled="busy || !mailConfigured || ['pending', 'sending'].includes(invite.status)" @click="remind(invite.email)">{{ invite.status === 'failed' ? 'Retry' : 'Remind' }}</v-btn>
            <v-btn small text :aria-label="`Remove ${invite.email} from waiting for`" :disabled="busy" @click="remove(invite)">Remove from waiting for</v-btn>
          </div>
        </div>
      </v-card-text>
    </v-card>
  </v-dialog>
</template>

<script>
import { get, fetchMethod, validateEmail } from "@/utils"

export default {
  name: "InvitationManager",
  props: { value: Boolean, eventId: { type: String, required: true } },
  data: () => ({ addresses: "", names: {}, message: "", list: [], showWaitingFor: false, loaded: false, mailConfigured: null, busy: false, loading: false, error: "", notice: "", timer: null }),
  computed: {
    pendingCount() { return this.list.filter(invite => !invite.responded).length },
    newEmails() { return [...new Set(this.addresses.split(/[,;\s]+/).filter(Boolean).map(email => email.toLowerCase()))] },
  },
  watch: {
    value: {
      immediate: true,
      handler(open) {
        clearInterval(this.timer)
        if (open) {
          this.error = ""; this.notice = ""
          this.load()
          this.timer = setInterval(() => { if (!this.busy) this.load() }, 3000)
        }
      },
    },
  },
  beforeDestroy() { clearInterval(this.timer) },
  methods: {
    status(invite) { return invite.responded ? "Responded" : ({ pending: "Queued", sending: "Sending", sent: "Sent · awaiting availability", failed: "Delivery failed", idle: "Awaiting availability" }[invite.status] || "Awaiting availability") },
    async load() {
      if (this.loading) return
      this.loading = true
      try {
        const data = await get(`/events/${this.eventId}/invites`)
        this.list = data.invitations
        this.mailConfigured = data.mailConfigured
        this.showWaitingFor = !!data.showWaitingFor
        this.loaded = true
        this.$emit("loaded", data)
      } catch (err) { this.error = err.parsed?.error || "Could not load invitees." }
      finally { this.loading = false }
    },
    async send(path, payload, method = "POST") {
      if (this.busy) return
      this.busy = true; this.error = ""; this.notice = ""
      try {
        const data = await fetchMethod(method, `/events/${this.eventId}/${path}`, payload)
        this.notice = method !== "POST" ? "Waiting list updated." : data.queued ? `${data.queued} email${data.queued === 1 ? '' : 's'} queued. Delivery status appears below.` : "No new emails queued. These people are already invited, have responded, or have a message queued/recently sent."
        if (path === "invites" && method === "POST") { this.addresses = ""; this.names = {} }
        await this.load()
      } catch (err) { this.error = err.parsed?.error || "Could not save changes. Refresh before retrying."; await this.load() }
      finally { this.busy = false }
    },
    add() {
      if (!this.newEmails.length || this.newEmails.some(email => !validateEmail(email))) { this.error = "Enter valid email addresses."; return }
      return this.send("invites", { invites: this.newEmails.map(email => ({ email, greetingName: this.names[email] || "", message: this.message })) })
    },
    remind(email) { return this.send("reminders", { emails: email ? [email] : [], message: this.message }) },
    setVisibility(showToGuests) { return this.send("waiting-for", { showToGuests }, "PUT") },
    saveName(invite, greetingName) { return this.send(`invites/${invite.id}`, { greetingName }, "PATCH") },
    remove(invite) { return this.send(`invites/${invite.id}`, {}, "DELETE") },
  },
}
</script>
