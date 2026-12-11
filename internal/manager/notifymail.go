package manager

// Email for notifications: one plain-text message through the customer's
// own SMTP relay (notify.go).
//
//   - starttls (the default, port 587): the relay must offer STARTTLS; a
//     relay that does not is refused, never fallen back to plain.
//   - tls (port 465): TLS from the first byte.
//   - none (port 25): for a relay inside the customer's network that takes
//     mail without a sign-in. A user name and password are never sent this
//     way (refused when the destination is saved, and again here).
//
// The relay's certificate is checked against the system's authorities, or
// against a pinned fingerprint. The password is kept with the sign-ins.

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

type smtpConf struct {
	Host        string
	Port        int
	TLS         string // starttls | tls | none
	User        string
	Password    string
	From        string
	To          []string
	Fingerprint string
	Helo        string
	Timeout     time.Duration
}

// loginAuth is the LOGIN mechanism (some relays offer it and not PLAIN).
// Like net/smtp's PLAIN it refuses a connection without TLS.
type loginAuth struct{ user, password, host string }

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("the connection is not encrypted: the password is not sent")
	}
	if server.Name != a.host {
		return "", nil, errors.New("wrong host name")
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSuffix(strings.TrimSpace(string(fromServer)), ":")) {
	case "username":
		return []byte(a.user), nil
	case "password":
		return []byte(a.password), nil
	}
	return nil, fmt.Errorf("the relay asked for %q during the sign-in", outLine(string(fromServer), 40))
}

// mailAddr is the bare address of "Name <a@b>".
func mailAddr(s string) string {
	if a, err := mail.ParseAddress(s); err == nil {
		return a.Address
	}
	return strings.TrimSpace(s)
}

// mailMessage is the message as it goes over the wire.
func mailMessage(c smtpConf, subject, body string, now time.Time) []byte {
	var b bytes.Buffer
	id := make([]byte, 12)
	rand.Read(id)
	host := c.Helo
	if host == "" || net.ParseIP(host) != nil {
		host = "hcimig.invalid"
	}
	h := func(k, v string) {
		b.WriteString(k + ": " + strings.NewReplacer("\r", " ", "\n", " ").Replace(v) + "\r\n")
	}
	h("From", c.From)
	h("To", strings.Join(c.To, ", "))
	h("Subject", mime.QEncoding.Encode("utf-8", strings.NewReplacer("\r", " ", "\n", " ").Replace(subject)))
	h("Date", now.Format(time.RFC1123Z))
	h("Message-ID", "<"+hex.EncodeToString(id)+"@"+host+">")
	h("MIME-Version", "1.0")
	h("Content-Type", "text/plain; charset=utf-8")
	h("Content-Transfer-Encoding", "quoted-printable")
	h("Auto-Submitted", "auto-generated")
	b.WriteString("\r\n")
	q := quotedprintable.NewWriter(&b)
	q.Write([]byte(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n")))
	q.Close()
	return b.Bytes()
}

// sendMail sends one message. Never under m.mu.
func sendMail(c smtpConf, subject, body string) error {
	if c.Timeout <= 0 {
		c.Timeout = 15 * time.Second
	}
	if c.TLS == "" {
		c.TLS = "starttls"
	}
	if c.TLS == "none" && c.User != "" {
		return errors.New("a user name and password are not sent over a connection without TLS")
	}
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	conn, err := (&net.Dialer{Timeout: c.Timeout}).Dial("tcp", addr)
	if err != nil {
		return fmt.Errorf("the SMTP relay %s could not be reached: %v", addr, err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(4 * c.Timeout)) // the whole conversation
	tcfg := outTLS(c.Host, c.Fingerprint)
	if c.TLS == "tls" {
		tc := tls.Client(conn, tcfg)
		if err := tc.Handshake(); err != nil {
			return fmt.Errorf("the SMTP relay %s: TLS: %v", addr, err)
		}
		conn = tc
	}
	cl, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		return fmt.Errorf("the SMTP relay %s did not greet: %v", addr, err)
	}
	defer cl.Close()
	helo := c.Helo
	if helo == "" {
		helo = "localhost"
	}
	if ip := net.ParseIP(helo); ip != nil {
		helo = "[" + helo + "]"
	}
	if err := cl.Hello(helo); err != nil {
		return fmt.Errorf("the SMTP relay %s refused the greeting: %w", addr, err)
	}
	if c.TLS == "starttls" {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return fmt.Errorf("the SMTP relay %s does not offer STARTTLS: nothing was sent. Use port 465 with \"tls\", or \"none\" only for a relay inside your network that takes mail without a sign-in", addr)
		}
		if err := cl.StartTLS(tcfg); err != nil {
			return fmt.Errorf("the SMTP relay %s: STARTTLS: %v", addr, err)
		}
	}
	if c.User != "" {
		ok, mechs := cl.Extension("AUTH")
		if !ok {
			return fmt.Errorf("the SMTP relay %s does not take a sign-in: leave the user empty if it takes mail without one", addr)
		}
		var auth smtp.Auth = smtp.PlainAuth("", c.User, c.Password, c.Host)
		if up := " " + strings.ToUpper(mechs) + " "; !strings.Contains(up, " PLAIN ") && strings.Contains(up, " LOGIN ") {
			auth = &loginAuth{c.User, c.Password, c.Host}
		}
		if err := cl.Auth(auth); err != nil {
			return fmt.Errorf("the SMTP relay %s refused the sign-in of %s: %w", addr, c.User, err)
		}
	}
	if err := cl.Mail(mailAddr(c.From)); err != nil {
		return fmt.Errorf("the SMTP relay %s refused the sender %s: %w", addr, mailAddr(c.From), err)
	}
	for _, to := range c.To {
		if err := cl.Rcpt(mailAddr(to)); err != nil {
			return fmt.Errorf("the SMTP relay %s refused the recipient %s: %w", addr, mailAddr(to), err)
		}
	}
	w, err := cl.Data()
	if err != nil {
		return fmt.Errorf("the SMTP relay %s refused the message: %w", addr, err)
	}
	if _, err := w.Write(mailMessage(c, subject, body, time.Now())); err != nil {
		return fmt.Errorf("the SMTP relay %s: %v", addr, err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("the SMTP relay %s refused the message: %w", addr, err)
	}
	cl.Quit()
	return nil
}
