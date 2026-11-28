// Package mail sends the e-mails by SMTP and keeps the ones that failed in a spool to retry.
package mail

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MJAZ93/Golytics/internal/triage"
)

// SMTP settings come from the environment (SMTP_HOST, SMTP_PORT, SMTP_USER, SMTP_PASS,
// SMTP_FROM), never from the config file, which may be in a repository.
type SMTP struct {
	Host, Port, User, Pass, From string
	To                           []string
	Timeout                      time.Duration
}

func FromEnv(to []string) (SMTP, error) {
	s := SMTP{Host: os.Getenv("SMTP_HOST"), Port: os.Getenv("SMTP_PORT"), User: os.Getenv("SMTP_USER"),
		Pass: os.Getenv("SMTP_PASS"), From: os.Getenv("SMTP_FROM"), To: to, Timeout: 30 * time.Second}
	if v := os.Getenv("GOLYTICS_TO"); v != "" {
		s.To = strings.Split(v, ",")
	}
	if s.Port == "" {
		s.Port = "587"
	}
	if s.From == "" {
		s.From = s.User
	}
	if s.Host == "" || s.From == "" || len(s.To) == 0 {
		return s, errors.New("SMTP_HOST, SMTP_FROM (or SMTP_USER) and e-mail recipients are required")
	}
	for i, t := range s.To {
		s.To[i] = strings.TrimSpace(t)
		if !reEmail.MatchString(s.To[i]) {
			return s, fmt.Errorf("%q is not an e-mail address (GOLYTICS_TO / email.to)", s.To[i])
		}
	}
	return s, nil
}

var reEmail = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// Build writes a multipart/alternative message (text + HTML), inside multipart/mixed when
// it carries files.
func Build(from string, to []string, m triage.Mail) []byte {
	boundary := "ado-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	at := m.At
	if at.IsZero() {
		at = time.Now()
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: Golytics <%s>\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@golytics>\r\nMIME-Version: 1.0\r\n",
		from, strings.Join(to, ", "), mime.QEncoding.Encode("utf-8", m.Subject), at.Format(time.RFC1123Z), boundary)
	if m.Kind == "urgent" {
		b.WriteString("X-Priority: 1\r\nImportance: high\r\n")
	}
	alt := boundary
	if len(m.Files) > 0 {
		alt = boundary + "-alt"
		fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=%q\r\n\r\n", boundary)
		fmt.Fprintf(&b, "--%s\r\nContent-Type: multipart/alternative; boundary=%q\r\n\r\n", boundary, alt)
	} else {
		fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", alt)
	}
	part := func(ct, body string) {
		fmt.Fprintf(&b, "--%s\r\nContent-Type: %s; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n", alt, ct)
		b.WriteString(wrap64(body))
	}
	part("text/plain", m.Text)
	part("text/html", m.HTML)
	fmt.Fprintf(&b, "--%s--\r\n", alt)
	for _, f := range m.Files {
		name := mime.QEncoding.Encode("utf-8", f.Name)
		fmt.Fprintf(&b, "\r\n--%s\r\nContent-Type: %s; charset=utf-8; name=%q\r\nContent-Disposition: attachment; filename=%q\r\nContent-Transfer-Encoding: base64\r\n\r\n",
			boundary, f.Type, name, name)
		b.WriteString(wrap64(string(f.Body)))
	}
	if len(m.Files) > 0 {
		fmt.Fprintf(&b, "--%s--\r\n", boundary)
	}
	return b.Bytes()
}

func (s SMTP) SendRaw(msg []byte) error {
	addr := net.JoinHostPort(s.Host, s.Port)
	var conn net.Conn
	var err error
	d := &net.Dialer{Timeout: s.Timeout}
	if s.Port == "465" {
		conn, err = tls.DialWithDialer(d, "tcp", addr, &tls.Config{ServerName: s.Host})
	} else {
		conn, err = d.Dial("tcp", addr)
	}
	if err != nil {
		return err
	}
	conn.SetDeadline(time.Now().Add(2 * s.Timeout))
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok && s.Port != "465" {
		if err := c.StartTLS(&tls.Config{ServerName: s.Host}); err != nil {
			return err
		}
	}
	if s.User != "" {
		if err := c.Auth(smtp.PlainAuth("", s.User, s.Pass, s.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(s.From); err != nil {
		return err
	}
	for _, t := range s.To {
		if err := c.Rcpt(strings.TrimSpace(t)); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// Sender sends now and spools on failure; Retry resends the spool.
type Sender struct {
	SMTP  SMTP
	Spool string // directory
	Logf  func(string, ...any)
}

func (s *Sender) Send(m triage.Mail) error {
	msg := Build(s.SMTP.From, s.SMTP.To, m)
	err := s.SMTP.SendRaw(msg)
	if err != nil {
		s.Logf("mail %q failed, spooled: %v", m.Subject, err)
		os.MkdirAll(s.Spool, 0o750)
		name := filepath.Join(s.Spool, fmt.Sprintf("%d.eml", time.Now().UnixNano()))
		if werr := os.WriteFile(name, msg, 0o640); werr != nil {
			s.Logf("spool: %v", werr)
		}
		return err
	}
	s.Logf("mail sent: %s", m.Subject)
	return nil
}

// Retry resends spooled mails, oldest first; gives up on mails older than 3 days.
func (s *Sender) Retry() {
	files, _ := filepath.Glob(filepath.Join(s.Spool, "*.eml"))
	sort.Strings(files)
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			continue
		}
		if time.Since(st.ModTime()) > 72*time.Hour {
			s.Logf("spool: dropping %s (3 days old)", filepath.Base(f))
			os.Remove(f)
			continue
		}
		msg, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if err := s.SMTP.SendRaw(msg); err != nil {
			return // still down: try again later
		}
		os.Remove(f)
		s.Logf("spool: resent %s", filepath.Base(f))
	}
}

func wrap64(s string) string {
	enc := base64Std(s)
	var b strings.Builder
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return b.String()
}
