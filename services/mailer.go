// Package services — mailer.go: minimal SMTP sender (net/smtp, no external deps).
// Best-effort: used for offer letters and other transactional mail. When SMTPHost
// is empty the sender is a no-op and callers report "email not configured".
package services

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"mime"
	"mime/multipart"
	"net"
	"net/smtp"
	"net/textproto"
	"path/filepath"
	"time"
)

// MailConfig carries SMTP connection settings.
type MailConfig struct {
	Host string
	Port int
	User string
	Pass string
	From string
}

// Enabled reports whether SMTP delivery is configured.
func (m MailConfig) Enabled() bool { return m.Host != "" && m.Port > 0 }

// Attachment is a binary file attached to a message.
type Attachment struct {
	Filename    string
	ContentType string
	Data        []byte
}

// Send delivers a plain-text message with optional attachments. Auth is used
// only when a username is configured.
func (m MailConfig) Send(to, subject, body string, attachments ...Attachment) error {
	if !m.Enabled() {
		return fmt.Errorf("smtp is not configured")
	}
	from := m.From
	if from == "" {
		from = "no-reply@saportal.local"
	}

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	header := textproto.MIMEHeader{}
	header.Set("Content-Type", "text/plain; charset=utf-8")
	header.Set("Content-Transfer-Encoding", "8bit")
	pw, err := w.CreatePart(header)
	if err != nil {
		return err
	}
	if _, err := pw.Write([]byte(body)); err != nil {
		return err
	}
	for _, a := range attachments {
		ct := a.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		ah := textproto.MIMEHeader{}
		ah.Set("Content-Type", fmt.Sprintf("%s; name=%q", ct, mime.QEncoding.Encode("utf-8", a.Filename)))
		ah.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", mime.QEncoding.Encode("utf-8", a.Filename)))
		ah.Set("Content-Transfer-Encoding", "base64")
		aw, err := w.CreatePart(ah)
		if err != nil {
			return err
		}
		// Write base64 in 76-column lines (SMTP max line length is 1000 chars,
		// and many servers enforce the RFC 5321 4.5.3.1.6 limit strictly).
		for start := 0; start < len(a.Data); start += 57 {
			end := start + 57
			if end > len(a.Data) {
				end = len(a.Data)
			}
			if _, err := aw.Write([]byte(base64.StdEncoding.EncodeToString(a.Data[start:end]) + "\r\n")); err != nil {
				return err
			}
		}
	}
	if err := w.Close(); err != nil {
		return err
	}

	msg := bytes.Buffer{}
	fmt.Fprintf(&msg, "From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=%s\r\n\r\n",
		from, to, mime.QEncoding.Encode("utf-8", subject), w.Boundary())
	msg.Write(buf.Bytes())

	addr := net.JoinHostPort(m.Host, fmt.Sprintf("%d", m.Port))
	dialer := &net.Dialer{Timeout: 8 * time.Second}
	conn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return fmt.Errorf("smtp dial: %w", err)
	}
	client, err := smtp.NewClient(conn, m.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("smtp client: %w", err)
	}
	defer client.Close()
	if m.User != "" {
		if err := client.Auth(smtp.PlainAuth("", m.User, m.Pass, m.Host)); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}
	if err := client.Mail(from); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	data, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := data.Write(msg.Bytes()); err != nil {
		return err
	}
	if err := data.Close(); err != nil {
		return err
	}
	return client.Quit()
}

// FilenameForAttachment keeps only the base name to avoid header injection.
func FilenameForAttachment(name string) string {
	base := filepath.Base(name)
	if base == "." || base == string(filepath.Separator) || base == "" {
		return "document.pdf"
	}
	return base
}
