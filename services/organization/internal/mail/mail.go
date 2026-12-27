package mail

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"
)

const timeout = 30 * time.Second

type Sender struct {
	host, port         string
	from               mail.Address
	username, password string
	roots              *x509.CertPool
}

type Message struct {
	ID      string
	To      string
	Subject string
	Body    string
	Date    time.Time
}

type RefusedError struct{ Err error }

func (e *RefusedError) Error() string { return e.Err.Error() }

func (e *RefusedError) Unwrap() error { return e.Err }

func FromEnv(lookup func(string) (string, bool)) (*Sender, error) {
	get := func(name string) string {
		v, _ := lookup(name)
		return strings.TrimSpace(v)
	}
	host, disabled := get("SMTP_HOST"), get("SMTP_DISABLED")
	switch {
	case disabled != "" && disabled != "true":
		return nil, errors.New("invalid configuration:\nSMTP_DISABLED: only true is allowed")
	case disabled == "true" && host == "":
		return nil, nil
	case disabled == "true" || host == "":
		return nil, errors.New("invalid configuration:\nSMTP_HOST: set the mail server of the customer or SMTP_DISABLED=true, not both")
	}
	s := &Sender{host: host, port: get("SMTP_PORT"), username: get("SMTP_USERNAME")}
	s.password, _ = lookup("SMTP_PASSWORD")
	if n, err := strconv.ParseUint(s.port, 10, 16); err != nil || n == 0 {
		return nil, fmt.Errorf("invalid configuration:\nSMTP_PORT: %q is not a port", s.port)
	}
	from, err := mail.ParseAddress(get("SMTP_FROM"))
	if err != nil {
		return nil, fmt.Errorf("invalid configuration:\nSMTP_FROM: %w", err)
	}
	s.from = *from
	if (s.username == "") != (s.password == "") {
		return nil, errors.New("invalid configuration:\nSMTP_USERNAME: needs SMTP_PASSWORD and the other way round")
	}
	if ca := get("SMTP_CA"); ca != "" {
		if s.roots, err = x509.SystemCertPool(); err != nil {
			return nil, fmt.Errorf("system certificates: %w", err)
		}
		if !s.roots.AppendCertsFromPEM([]byte(ca)) {
			return nil, errors.New("invalid configuration:\nSMTP_CA: no certificate in PEM")
		}
	}
	return s, nil
}

func (s *Sender) From() string { return s.from.Address }

func (s *Sender) Send(ctx context.Context, m Message) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	if err := client.Mail(s.from.Address); err != nil {
		return fmt.Errorf("sender: %w", err)
	}
	if err := client.Rcpt(m.To); err != nil {
		return refused("recipient", err)
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("data: %w", err)
	}
	if _, err := w.Write(s.encode(m)); err != nil {
		return fmt.Errorf("data: %w", err)
	}
	if err := w.Close(); err != nil {
		return refused("message", err)
	}
	_ = client.Quit()
	return nil
}

func refused(what string, err error) error {
	err = fmt.Errorf("%s: %w", what, err)
	var answer *textproto.Error
	if errors.As(err, &answer) && answer.Code >= 500 {
		return &RefusedError{Err: err}
	}
	return err
}

func (s *Sender) connect(ctx context.Context) (*smtp.Client, error) {
	secure := &tls.Config{ServerName: s.host, RootCAs: s.roots, MinVersion: tls.VersionTLS12}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(s.host, s.port))
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	implicit := s.port == "465"
	if implicit {
		conn = tls.Client(conn, secure)
	}
	client, err := smtp.NewClient(conn, s.host)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("greeting: %w", err)
	}
	if err := s.secure(client, implicit, secure); err != nil {
		_ = client.Close()
		return nil, err
	}
	return client, nil
}

func (s *Sender) secure(client *smtp.Client, implicit bool, config *tls.Config) error {
	if !implicit {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("the mail server does not offer STARTTLS")
		}
		if err := client.StartTLS(config); err != nil {
			return fmt.Errorf("starttls: %w", err)
		}
	}
	if s.username == "" {
		return nil
	}
	if err := client.Auth(login{s}); err != nil {
		return fmt.Errorf("sign in: %w", err)
	}
	return nil
}

type login struct{ *Sender }

func (l login) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("no TLS")
	}
	if slices.Contains(server.Auth, "PLAIN") || !slices.Contains(server.Auth, "LOGIN") {
		return "PLAIN", []byte("\x00" + l.username + "\x00" + l.password), nil
	}
	return "LOGIN", nil, nil
}

func (l login) Next(prompt []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(prompt))) {
	case "username:":
		return []byte(l.username), nil
	case "password:":
		return []byte(l.password), nil
	}
	return nil, errors.New("unexpected prompt")
}

func (s *Sender) encode(m Message) []byte {
	_, domain, _ := strings.Cut(s.from.Address, "@")
	var b bytes.Buffer
	for _, h := range [][2]string{
		{"From", s.from.String()},
		{"To", (&mail.Address{Address: m.To}).String()},
		{"Subject", mime.BEncoding.Encode("utf-8", m.Subject)},
		{"Date", m.Date.Format(time.RFC1123Z)},
		{"Message-ID", "<" + m.ID + "@" + domain + ">"},
		{"Auto-Submitted", "auto-generated"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "base64"},
	} {
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	b.WriteString("\r\n")
	for line := range slices.Chunk([]byte(base64.StdEncoding.EncodeToString([]byte(m.Body))), 76) {
		b.Write(line)
		b.WriteString("\r\n")
	}
	return b.Bytes()
}
