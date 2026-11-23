//go:build e2e

package e2e

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/services/attendance/internal/attendance"
)

var errOffline = errors.New("kiosk offline")

type statusError struct {
	status int
	body   []byte
}

func (e *statusError) Error() string { return fmt.Sprintf("status %d: %s", e.status, e.body) }

type clock struct{ wall time.Time }

type kioskEvent struct {
	ID            uuid.UUID  `json:"id"`
	QR            string     `json:"qr"`
	Kind          string     `json:"kind"`
	At            time.Time  `json:"at"`
	DeviceTime    *time.Time `json:"deviceTime,omitempty"`
	UncertainTime bool       `json:"uncertainTime"`
}

type kioskState struct {
	DeviceID   uuid.UUID                       `json:"deviceId"`
	Subject    string                          `json:"subject"`
	KeyID      string                          `json:"keyId"`
	Issuer     string                          `json:"issuer"`
	Project    string                          `json:"projectId"`
	PrivateKey []byte                          `json:"privateKey"`
	Keys       map[uuid.UUID]ed25519.PublicKey `json:"keys"`
	Queue      []kioskEvent                    `json:"queue"`
}

type anchor struct {
	server  time.Time
	counter time.Duration
}

type kiosk struct {
	file       string
	state      kioskState
	clock      *clock
	counter    time.Duration
	anchor     *anchor
	online     bool
	attendance string
	token      string
}

func bootKiosk(file string, c *clock) (*kiosk, error) {
	k := &kiosk{file: file, clock: c, attendance: attendanceURL}
	raw, err := os.ReadFile(file) //nolint:gosec
	switch {
	case errors.Is(err, os.ErrNotExist):
		return k, nil
	case err != nil:
		return nil, err
	}
	return k, json.Unmarshal(raw, &k.state)
}

func (k *kiosk) save() error {
	raw, err := json.Marshal(k.state) //nolint:gosec
	if err != nil {
		return err
	}
	return os.WriteFile(k.file, raw, 0o600)
}

func (k *kiosk) advance(d time.Duration) {
	k.counter += d
	k.clock.wall = k.clock.wall.Add(d)
}

func (k *kiosk) pair(ctx context.Context, code string) error {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return err
	}
	public := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	status, _, raw, err := request(ctx, http.MethodPost, organizationURL+"/v1/pairings", "", map[string]string{"code": code, "publicKey": string(public)}, "")
	if err != nil {
		return err
	}
	if status != http.StatusCreated {
		return &statusError{status, raw}
	}
	if err := json.Unmarshal(raw, &k.state); err != nil {
		return err
	}
	if k.state.PrivateKey, err = x509.MarshalPKCS8PrivateKey(key); err != nil {
		return err
	}
	return k.save()
}

func (k *kiosk) fetchToken(ctx context.Context) (string, error) {
	parsed, err := x509.ParsePKCS8PrivateKey(k.state.PrivateKey)
	if err != nil {
		return "", err
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: parsed}, (&jose.SignerOptions{}).WithHeader("kid", k.state.KeyID))
	if err != nil {
		return "", err
	}
	now := time.Now()
	assertion, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: k.state.Subject, Subject: k.state.Subject, Audience: jwt.Audience{k.state.Issuer},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(time.Hour)),
	}).Serialize()
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
		"scope":      {"openid urn:zitadel:iam:org:project:id:" + k.state.Project + ":aud"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.state.Issuer+"/oauth/v2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		return "", fmt.Errorf("token refused (%d): %s", resp.StatusCode, out.Error)
	}
	return out.AccessToken, nil
}

func (k *kiosk) call(ctx context.Context, method, path string, body any) ([]byte, error) {
	if !k.online {
		return nil, errOffline
	}
	if k.token == "" {
		token, err := k.fetchToken(ctx)
		if err != nil {
			return nil, err
		}
		k.token = token
	}
	status, _, raw, err := request(ctx, method, k.attendance+path, k.token, body, "")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &statusError{status, raw}
	}
	return raw, nil
}

func (k *kiosk) takeAnchor(ctx context.Context) error {
	raw, err := k.call(ctx, http.MethodGet, "/v1/kiosk/anchor", nil)
	if err != nil {
		return err
	}
	var a struct {
		ServerTime time.Time `json:"serverTime"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return err
	}
	k.anchor = &anchor{server: a.ServerTime, counter: k.counter}
	return nil
}

func (k *kiosk) loadConfig(ctx context.Context) error {
	raw, err := k.call(ctx, http.MethodGet, "/v1/kiosk/config", nil)
	if err != nil {
		return err
	}
	var c struct {
		Keys []struct {
			ID        uuid.UUID `json:"id"`
			PublicKey []byte    `json:"publicKey"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return err
	}
	k.state.Keys = map[uuid.UUID]ed25519.PublicKey{}
	for _, key := range c.Keys {
		k.state.Keys[key.ID] = key.PublicKey
	}
	return k.save()
}

func (k *kiosk) scan(qr, kind string) (kioskEvent, error) {
	badge, err := attendance.ParseQR(qr)
	if err != nil {
		return kioskEvent{}, err
	}
	if !badge.SignedBy(k.state.Keys[badge.KeyID]) {
		return kioskEvent{}, fmt.Errorf("badge %s not signed by a known key", badge.BadgeID)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return kioskEvent{}, err
	}
	device := k.clock.wall.Truncate(time.Millisecond)
	e := kioskEvent{ID: id, QR: qr, Kind: kind, At: device, DeviceTime: &device, UncertainTime: true}
	if k.anchor != nil {
		e.At, e.UncertainTime = k.anchor.server.Add(k.counter-k.anchor.counter).Truncate(time.Millisecond), false
	}
	k.state.Queue = append(k.state.Queue, e)
	return e, k.save()
}

type result struct {
	ID     uuid.UUID `json:"id"`
	Status string    `json:"status"`
	Reason string    `json:"reason"`
}

func (k *kiosk) submit(ctx context.Context, events []kioskEvent) ([]result, error) {
	raw, err := k.call(ctx, http.MethodPost, "/v1/kiosk/attendance-events", map[string]any{"events": events})
	if err != nil {
		return nil, err
	}
	var out struct {
		Results []result `json:"results"`
	}
	return out.Results, json.Unmarshal(raw, &out)
}

func (k *kiosk) flush(ctx context.Context) ([]result, error) {
	results, err := k.submit(ctx, k.state.Queue)
	if err != nil {
		return nil, err
	}
	done := map[uuid.UUID]bool{}
	for _, r := range results {
		done[r.ID] = true
	}
	kept := k.state.Queue[:0]
	for _, e := range k.state.Queue {
		if !done[e.ID] {
			kept = append(kept, e)
		}
	}
	k.state.Queue = kept
	return results, k.save()
}
