// Added by Jack de Haan, 2026-11-27 (meet fork of Timeful). See NOTICE.
package email

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"
)

func TestDeliverSMTPAcceptance(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	t.Setenv("SMTP_HOST", "127.0.0.1")
	t.Setenv("SMTP_PORT", port)
	t.Setenv("SMTP_USER", "sender@example.test")
	t.Setenv("SMTP_PASS", "fake-test-password")
	t.Setenv("SMTP_FROM", "sender@example.test")
	received := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		fmt.Fprint(conn, "220 localhost test SMTP\r\n")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			command := strings.ToUpper(strings.Fields(line)[0])
			switch command {
			case "EHLO":
				fmt.Fprint(conn, "250-localhost\r\n250 AUTH PLAIN\r\n")
			case "AUTH":
				fmt.Fprint(conn, "235 authenticated\r\n")
			case "MAIL", "RCPT":
				fmt.Fprint(conn, "250 OK\r\n")
			case "DATA":
				fmt.Fprint(conn, "354 end with dot\r\n")
				var data strings.Builder
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if line == ".\r\n" {
						break
					}
					data.WriteString(line)
				}
				received <- data.String()
				fmt.Fprint(conn, "250 accepted\r\n")
			case "QUIT":
				fmt.Fprint(conn, "221 bye\r\n")
				return
			default:
				fmt.Fprint(conn, "500 unexpected command\r\n")
			}
		}
	}()
	if err := Deliver("Jack\r\nInjected: header", "recipient@example.test", "Availability\r\nBcc: victim@example.test", "<p>Test only</p>"); err != nil {
		t.Fatal(err)
	}
	message := <-received
	if strings.Contains(message, "\r\nBcc:") || strings.Contains(message, "\r\nInjected:") {
		t.Fatal("SMTP header injection")
	}
	if !strings.Contains(message, "<p>Test only</p>") {
		t.Fatal("missing message body")
	}
}

func TestDeliverRejectsInvalidRecipients(t *testing.T) {
	t.Setenv("SMTP_HOST", "localhost")
	t.Setenv("SMTP_USER", "test")
	t.Setenv("SMTP_PASS", "test")
	t.Setenv("SMTP_FROM", "sender@example.test")
	if Deliver("Jack", "recipient@example.test\r\nBcc: victim@example.test", "test", "test") == nil {
		t.Fatal("accepted injected recipient")
	}
	t.Setenv("SMTP_HOST", "")
	if Deliver("Jack", "recipient@example.test", "test", "test") == nil {
		t.Fatal("missing SMTP configuration treated as sent")
	}
}
