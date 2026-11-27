<!-- Modified by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE. -->
<template>
  <v-dialog
    :value="value"
    @input="(e) => $emit('input', e)"
    width="400"
    content-class="tw-m-0"
  >
    <v-card>
      <v-card-title class="tw-flex">
        <div>Join slot <span v-if="!authUser">as</span></div>
        <v-spacer />
        <v-btn icon @click="$emit('input', false)">
          <v-icon>mdi-close</v-icon>
        </v-btn>
      </v-card-title>
      <v-card-text>
        <div class="mb-2">
          <SignUpBlock :signUpBlock="signUpBlock" infoOnly></SignUpBlock>
        </div>

        <v-form
          ref="form"
          v-model="formValid"
          lazy-validation
          class="tw-flex tw-flex-col tw-gap-y-4"
          onsubmit="return false;"
        >
          <div v-if="!authUser" class="tw-flex tw-flex-col tw-gap-y-4">
            <v-text-field
              v-model="name"
              @keyup.enter="submit"
              :rules="nameRules"
              placeholder="Enter your name..."
              autofocus
              hide-details="auto"
              autocomplete="off"
              solo
            ></v-text-field>
            <v-text-field
              v-if="event.collectEmails || invitation"
              v-model="email"
              :readonly="!!invitation"
              @keyup.enter="submit"
              :rules="emailRules"
              placeholder="Enter your email..."
              :hint="invitation ? 'This email links your response to your invitation.' : 'The event creator is collecting email addresses.'"
              persistent-hint
              solo
            ></v-text-field>
          </div>

          <v-text-field
            v-if="!authUser"
            v-model="password"
            label="Edit password (optional)"
            type="password"
            autocomplete="new-password"
            hint="Keep this password to change your response later. Without a password, only the admin can make changes."
            persistent-hint
            :rules="passwordRules"
            solo
          />
          <div v-if="authUser">
            NOTE: After joining a slot,
            <span class="tw-font-bold"
              >you will need to contact the sign up creator in order to edit
              your slot.</span
            >
          </div>

          <div v-if="event.blindAvailabilityEnabled">
            The sign up creator has hidden attendees from each other.
            <span class="tw-font-bold"
              >Your name will only be visible to you.</span
            >
          </div>

          <div class="tw-flex">
            <v-spacer />
            <v-btn
              @click="submit"
              class="tw-bg-green"
              :dark="formValid"
              :disabled="!formValid"
            >
              Join slot
            </v-btn>
          </div>
        </v-form>
      </v-card-text>
    </v-card>
  </v-dialog>
</template>

<script>
import { isPhone, validateEmail } from "@/utils"
import { mapState } from "vuex"

import SignUpBlock from "./SignUpBlock.vue"

export default {
  name: "SignUpForSlotDialog",

  emits: ["input", "submit"],

  components: { SignUpBlock },

  props: {
    value: { type: Boolean, required: true },
    event: { type: Object, required: true },
    signUpBlock: { type: Object, required: true },
    invitation: { type: Object, default: null },
  },

  data() {
    return {
      formValid: false,
      name: this.invitation?.greetingName || "",
      email: this.invitation?.email || "",
      password: "",
      passwordRules: [(value) => new TextEncoder().encode(value || "").length <= 72 || "Password is too long. Try a shorter one."],
      nameRules: [],
      emailRules: [],
    }
  },

  computed: {
    ...mapState(["authUser"]),
    isPhone() {
      return isPhone(this.$vuetify)
    },
  },

  methods: {
    submit() {
      // Set rules only on submit
      this.nameRules = [
        (name) => !!name || "Name is required",
        // (name) =>
        //   !this.signUpBlock.respondents.includes(name) || "Name already taken",
      ]
      this.emailRules = [
        (email) => !!email || "Email is required",
        (email) => !!validateEmail(email) || "Invalid email",
      ]

      this.$nextTick(() => {
        if (!this.$refs.form.validate()) return

        this.$emit("submit", { name: this.name, email: this.email, password: this.password })
        this.password = ""
      })
    },
  },

  watch: {
    invitation(invitation) {
      if (this.value && invitation) {
        if (!this.name) this.name = invitation.greetingName || ""
        this.email = invitation.email
      }
    },
    value() {
      this.password = ""
      if (this.value) {
        this.name = this.invitation?.greetingName || ""
        this.email = this.invitation?.email || ""
        this.nameRules = []
        this.emailRules = []

        this.$refs.form?.resetValidation()
      }
    },
    name() {
      // Default rules before submitting
      this.nameRules = [
        // (name) => !this.respondents.includes(name) || "Name already taken",
      ]
    },
    email() {
      // Default rules before submitting
      this.emailRules = []
    },
  },
}
</script>
