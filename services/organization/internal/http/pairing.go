package http

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

type Pairing struct {
	Provider   store.IdentityProvider
	Issuer     string
	Project    string
	PublicURL  string
	InstanceCA string
	Now        func() time.Time
	Logins     *auth.LoginVerifier
}

var instanceCA = regexp.MustCompile(`^[0-9a-f]{64}$`)

func InstanceCA(sha256 string) (string, error) {
	if sha256 != "" && !instanceCA.MatchString(sha256) {
		return "", errors.New("must be the SHA-256 of the instance CA certificate: 64 lowercase hex characters")
	}
	return sha256, nil
}

func pairingQR(url, code, ca string) ([]byte, error) {
	return json.Marshal(struct {
		URL  string `json:"url"`
		Code string `json:"code"`
		CA   string `json:"ca,omitempty"`
	}{url, code, ca})
}

const maxFailedPairings = 20

type limiter struct {
	mu       sync.Mutex
	window   time.Time
	failures int
}

func (l *limiter) blocked(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.window) >= time.Minute {
		l.window, l.failures = now, 0
	}
	return l.failures >= maxFailedPairings
}

func (l *limiter) fail(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.window) >= time.Minute {
		l.window, l.failures = now, 0
	}
	l.failures++
}

func (a API) CreatePairingCode(w http.ResponseWriter, r *http.Request, id api.Id) {
	if err := a.organizationWide(r, manageDevices); err != nil {
		fail(w, r, err)
		return
	}
	code, expires, err := a.store.CreatePairingCode(sensitive(r, api.AccessOperationPairingCode).Context(), id)
	if err != nil {
		fail(w, r, err)
		return
	}
	content, err := pairingQR(a.pairing.PublicURL, code, a.pairing.InstanceCA)
	if err != nil {
		fail(w, r, err)
		return
	}
	png, err := qrPNG(string(content))
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, 0, api.PairingCode{Code: code, ExpiresAt: expires, Qr: png})
}

func (a API) PairDevice(w http.ResponseWriter, r *http.Request) {
	now := a.pairing.Now()
	if a.limiter.blocked(now) {
		problem(w, r, http.StatusTooManyRequests, "too_many_attempts", "")
		return
	}
	var in api.PairingRequest
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	key, err := store.ParseDevicePublicKey(in.PublicKey)
	if err != nil {
		fail(w, r, err)
		return
	}
	p, err := a.store.Pair(r.Context(), a.pairing.Provider, in.Code, key)
	if err != nil {
		if isInvalidPairing(err) {
			a.limiter.fail(now)
			slog.WarnContext(r.Context(), "pairing refused")
		}
		fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, 0, api.Pairing{
		DeviceId: p.DeviceID, Subject: p.Subject, KeyId: p.KeyID, Issuer: a.pairing.Issuer, ProjectId: a.pairing.Project,
	})
}

func isInvalidPairing(err error) bool {
	return errors.Is(err, organization.ErrInvalidPairingCode)
}
