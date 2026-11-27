// Package email is a tiny SMTP sender for meet's operator notifications.
//
// Added by Jack de Haan, 2026 (meet fork of Timeful). See NOTICE.
// Timeful sent mail via Listmonk + Google Cloud Tasks, both disabled in this
// fork. This replaces them with plain SMTP (e.g. a Gmail app password) so the
// operator can be notified when someone responds and invitees can be emailed a
// poll link. Everything is a no-op unless SMTP_* is configured, mirroring how
// the listmonk service degrades gracefully.
package email

import (
	"crypto/tls"
	"errors"
	"fmt"
	"html"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strings"
	"time"

	"schej.it/server/logger"
)

// FromDisplayName resolves the "From" display name shown in recipients' inboxes:
// a per-send override, else the SMTP_FROM_NAME env, else a sensible default.
func FromDisplayName(override string) string {
	if name := strings.TrimSpace(override); name != "" {
		return name
	}
	if name := strings.TrimSpace(os.Getenv("SMTP_FROM_NAME")); name != "" {
		return name
	}
	return "Jack de Haan"
}

// Enabled reports whether SMTP delivery is configured.
func Enabled() bool {
	return os.Getenv("SMTP_HOST") != "" &&
		os.Getenv("SMTP_USER") != "" &&
		os.Getenv("SMTP_PASS") != ""
}

// OperatorEmail is the default recipient for owner notifications — used for
// Mensa-created events, which have no owner user to look up.
func OperatorEmail() string {
	return strings.TrimSpace(os.Getenv("OPERATOR_EMAIL"))
}

// Send delivers a single HTML email. fromName sets the "From" display name
// shown in the recipient's inbox (empty → the configured default). It is a no-op
// (with no error) when SMTP is not configured or the recipient is empty, and it
// never panics — send failures are logged, since email is best-effort and must
// not break a response.
func Send(fromName, to, subject, htmlBody string) {
	if !Enabled() || strings.TrimSpace(to) == "" {
		return
	}
	if err := Deliver(fromName, to, subject, htmlBody); err != nil {
		logger.StdErr.Printf("email: send to %s failed: %v", to, err)
	}
}

// Deliver reports SMTP acceptance to the persistent invitation queue. A failed
// connection is never presented as a sent invitation. All network work is bounded.
func Deliver(fromName, to, subject, htmlBody string) error {
	if !Enabled() {
		return errors.New("email delivery is not configured")
	}

	host := os.Getenv("SMTP_HOST")
	port := os.Getenv("SMTP_PORT")
	if port == "" {
		port = "587"
	}
	user := os.Getenv("SMTP_USER")
	pass := os.Getenv("SMTP_PASS")
	from := os.Getenv("SMTP_FROM")
	if from == "" {
		from = user
	}
	if strings.ContainsAny(to+from, "\r\n") {
		return errors.New("invalid email address")
	}
	if _, err := mail.ParseAddress(to); err != nil {
		return err
	}
	if _, err := mail.ParseAddress(from); err != nil {
		return err
	}
	fromName = strings.Join(strings.Fields(FromDisplayName(fromName)), " ")
	subject = mime.QEncoding.Encode("utf-8", strings.Join(strings.Fields(subject), " "))

	// The header From carries a display name ("Jack de Haan" <meet@…>); the SMTP
	// envelope sender below stays the bare address. mail.Address handles the
	// RFC-correct quoting/encoding of the name.
	fromHeader := (&mail.Address{Name: fromName, Address: from}).String()

	headers := map[string]string{
		"From":         fromHeader,
		"To":           to,
		"Subject":      subject,
		"MIME-Version": "1.0",
		"Content-Type": `text/html; charset="UTF-8"`,
	}
	var b strings.Builder
	for k, v := range headers {
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	b.WriteString("\r\n")
	b.WriteString(htmlBody)

	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 10*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return err
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); ok {
		if err := client.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if err := client.Auth(smtp.PlainAuth("", user, pass, host)); err != nil {
		return err
	}
	if err := client.Mail(from); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(b.String())); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// DATA's successful response means accepted; QUIT failure must not cause
	// a retry of mail the SMTP server has already accepted.
	_ = client.Quit()
	return nil
}

// SimpleBody renders a minimal dark-themed HTML email: a greeting, a line of
// body text (may contain inline HTML), and a call-to-action button linking to
// url.
func SimpleBody(greetingName, bodyHTML, url, ctaLabel string) string {
	greeting := "Hi"
	if strings.TrimSpace(greetingName) != "" {
		greeting = "Hi " + greetingName
	}
	return fmt.Sprintf(`<div style="font-family:'Spectral',Georgia,serif;background:#0a0a0a;color:#f4f4f4;padding:28px;border-radius:12px;max-width:520px;margin:auto">
  <div style="font-size:22px;font-weight:700;letter-spacing:1px;margin-bottom:16px">meet with jdh</div>
  <p style="font-size:15px;line-height:1.6;margin:0 0 8px">%s,</p>
  <p style="font-size:15px;line-height:1.6;margin:0 0 20px">%s</p>
  <a href="%s" style="display:inline-block;background:#621f6deb;color:#fe0000;text-decoration:none;padding:10px 18px;border-radius:8px;font-weight:600">%s</a>
  <p style="font-size:12px;color:#888;margin-top:24px">meet.jackdehaan.com — a private availability poll (aka jack just being extra and not wanting to use when2meet).</p>
</div>`, html.EscapeString(greeting), bodyHTML, html.EscapeString(url), html.EscapeString(ctaLabel))
}
