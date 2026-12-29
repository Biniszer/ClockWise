package mail

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/smtp"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

func certificate(t *testing.T) (cert, key string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mail"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(kind string, b []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}))
	}
	return encode("CERTIFICATE", der), encode("PRIVATE KEY", raw)
}

type server struct {
	api string
	env map[string]string
}

func mailpit(t *testing.T) server {
	t.Helper()
	ctx := context.Background()
	cert, key := certificate(t)
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true, ContainerRequest: testcontainers.ContainerRequest{
		Image: "axllent/mailpit:v1.31.5", ExposedPorts: []string{"1025/tcp", "8025/tcp"},
		Env: map[string]string{
			"MP_SMTP_TLS_CERT": "/cert.pem", "MP_SMTP_TLS_KEY": "/key.pem", "MP_SMTP_REQUIRE_STARTTLS": "true",
			"MP_SMTP_AUTH": "clockwise:secret", "MP_ENABLE_CHAOS": "true", "MP_DISABLE_VERSION_CHECK": "true",
		},
		Files: []testcontainers.ContainerFile{
			{Reader: strings.NewReader(cert), ContainerFilePath: "/cert.pem", FileMode: 0o644},
			{Reader: strings.NewReader(key), ContainerFilePath: "/key.pem", FileMode: 0o644},
		},
		WaitingFor: wait.ForHTTP("/readyz").WithPort("8025/tcp"),
	}})
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatal(err)
	}
	host, err := c.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	smtpPort, err := c.MappedPort(ctx, "1025/tcp")
	if err != nil {
		t.Fatal(err)
	}
	apiPort, err := c.MappedPort(ctx, "8025/tcp")
	if err != nil {
		t.Fatal(err)
	}
	return server{api: "http://" + net.JoinHostPort(host, apiPort.Port()) + "/api/v1", env: map[string]string{
		"SMTP_HOST": host, "SMTP_PORT": smtpPort.Port(), "SMTP_FROM": "ClockWise <noreply@clockwise.test>",
		"SMTP_USERNAME": "clockwise", "SMTP_PASSWORD": "secret", "SMTP_CA": cert,
	}}
}

func (s server) request(t *testing.T, method, path, body string, out any) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, s.api+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: %d %s %v", method, path, res.StatusCode, raw, err)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatal(err)
		}
	}
}

func (s server) sender(t *testing.T, change map[string]string) *Sender {
	t.Helper()
	sender, err := FromEnv(func(name string) (string, bool) {
		if v, ok := change[name]; ok {
			return v, true
		}
		v, ok := s.env[name]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	return sender
}

func TestE01SendsOverTLSAndTellsRefusalFromOutage(t *testing.T) {
	s := mailpit(t)
	ctx := context.Background()
	body := strings.Repeat("Zażółć gęślą jaźń — reset logowania\n", 20)
	m := Message{ID: "0191", To: "anna@example.com", Subject: "Operacja: żółć\r\nBcc: obcy@example.com", Body: body, Date: time.Now()}
	if err := s.sender(t, nil).Send(ctx, m); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Subject, Text string
		From          struct{ Name, Address string }
		To, Bcc       []struct{ Address string }
	}
	s.request(t, http.MethodGet, "/message/latest", "", &got)
	if strings.ReplaceAll(got.Text, "\r\n", "\n") != body || got.From.Address != "noreply@clockwise.test" || got.From.Name != "ClockWise" ||
		len(got.To) != 1 || got.To[0].Address != m.To || len(got.Bcc) != 0 || !strings.HasPrefix(got.Subject, "Operacja: żółć") {
		t.Fatalf("message = %+v", got)
	}

	permanent := func(err error) bool {
		var refused *RefusedError
		return errors.As(err, &refused)
	}
	for name, change := range map[string]map[string]string{
		"wrong password":   {"SMTP_PASSWORD": "other"},
		"unknown issuer":   {"SMTP_CA": ""},
		"nobody listening": {"SMTP_PORT": "1"},
		"not signed in":    {"SMTP_USERNAME": "", "SMTP_PASSWORD": ""},
	} {
		if err := s.sender(t, change).Send(ctx, m); err == nil || permanent(err) {
			t.Fatalf("%s: %v, want an error worth retrying", name, err)
		}
	}
	for code, want := range map[string]bool{"451": false, "550": true} {
		s.request(t, http.MethodPut, "/chaos", `{"Recipient":{"ErrorCode":`+code+`,"Probability":100}}`, nil)
		if err := s.sender(t, nil).Send(ctx, m); err == nil || permanent(err) != want {
			t.Fatalf("recipient answered %s: %v", code, err)
		}
	}
}

func TestE02ConfigurationIsExplicit(t *testing.T) {
	valid := map[string]string{"SMTP_HOST": "mail", "SMTP_PORT": "587", "SMTP_FROM": "a@example.com"}
	load := func(change map[string]string) (*Sender, error) {
		return FromEnv(func(name string) (string, bool) {
			if v, ok := change[name]; ok {
				return v, true
			}
			return valid[name], true
		})
	}
	if s, err := load(nil); err != nil || s == nil || s.From() != "a@example.com" {
		t.Fatalf("valid: %v %v", s, err)
	}
	if s, err := load(map[string]string{"SMTP_HOST": "", "SMTP_DISABLED": "true"}); err != nil || s != nil {
		t.Fatalf("turned off: %v %v", s, err)
	}
	for name, change := range map[string]map[string]string{
		"nothing": {"SMTP_HOST": ""}, "both": {"SMTP_DISABLED": "true"}, "disabled=false": {"SMTP_DISABLED": "false"}, "port": {"SMTP_PORT": "smtp"},
		"from": {"SMTP_FROM": "nobody"}, "no password": {"SMTP_USERNAME": "u"}, "ca": {"SMTP_CA": "x"},
	} {
		if _, err := load(change); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

func TestE03SignInMethods(t *testing.T) {
	l := login{&Sender{username: "u", password: "p"}}
	if _, _, err := l.Start(&smtp.ServerInfo{Auth: []string{"PLAIN"}}); err == nil {
		t.Fatal("password sent without TLS")
	}
	if method, first, err := l.Start(&smtp.ServerInfo{TLS: true, Auth: []string{"LOGIN", "PLAIN"}}); err != nil || method != "PLAIN" || string(first) != "\x00u\x00p" {
		t.Fatalf("plain: %s %q %v", method, first, err)
	}
	if method, first, err := l.Start(&smtp.ServerInfo{TLS: true, Auth: []string{"LOGIN"}}); err != nil || method != "LOGIN" || first != nil {
		t.Fatalf("login: %s %q %v", method, first, err)
	}
	for prompt, want := range map[string]string{"Username:": "u", "Password:": "p"} {
		if got, err := l.Next([]byte(prompt), true); err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", prompt, got, err)
		}
	}
}
