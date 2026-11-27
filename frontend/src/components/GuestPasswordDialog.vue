<!-- Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE. -->
<template>
  <v-dialog :value="value" @input="$emit('input', $event)" max-width="420">
    <v-card>
      <v-card-title>Edit {{ name }}'s availability</v-card-title>
      <v-card-text>
        <p>Enter the password chosen when this response was first added.</p>
        <v-text-field
          v-model="password"
          label="Edit password"
          type="password"
          autocomplete="current-password"
          autofocus
          outlined
          :error-messages="error"
          :disabled="loading"
          @keyup.enter="submit"
        />
      </v-card-text>
      <v-card-actions>
        <v-spacer />
        <v-btn text @click="$emit('input', false)">Cancel</v-btn>
        <v-btn color="primary" :loading="loading" @click="submit">Continue</v-btn>
      </v-card-actions>
    </v-card>
  </v-dialog>
</template>

<script>
import { post } from "@/utils"

export default {
  name: "GuestPasswordDialog",
  props: {
    value: Boolean,
    name: { type: String, default: "" },
    eventId: { type: String, required: true },
  },
  data: () => ({ password: "", error: "", loading: false }),
  watch: {
    value() {
      this.password = ""
      this.error = ""
    },
  },
  methods: {
    async submit() {
      if (this.loading) return
      const name = this.name
      const password = this.password
      this.loading = true
      this.error = ""
      try {
        await post(`/events/${this.eventId}/verify-guest`, { name, password })
        // A closed or replaced dialog must not reopen an earlier edit session.
        if (this.value && name === this.name) {
          this.$emit("verified", { name, password })
          this.$emit("input", false)
        }
      } catch (err) {
        this.error = err.parsed?.error || "Could not verify the password. Try again."
      } finally {
        this.loading = false
        this.password = ""
      }
    },
  },
}
</script>
