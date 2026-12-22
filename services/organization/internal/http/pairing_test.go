package http

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/gen/permissions"
	orgv1 "github.com/Biniszer/clockwise/services/organization/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

func publicKeyPEM(t *testing.T, bits int) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func (e env) device(name string) api.Device {
	e.t.Helper()
	return into[api.Device](e.t, e.call("POST", "/v1/devices", map[string]any{"name": name}).expect(e.t, http.StatusCreated))
}

func (e env) pairingCode(device uuid.UUID) api.PairingCode {
	e.t.Helper()
	c := into[api.PairingCode](e.t, e.call("POST", "/v1/devices/"+device.String()+"/pairing-code", nil).expect(e.t, http.StatusCreated))
	expectQR(e.t, c.Qr, `{"url":"`+testPublicURL+`","code":"`+c.Code+`","ca":"`+testInstanceCA+`"}`)
	return c
}

func (e env) pair(code, key string) response {
	e.t.Helper()
	anonymous := e
	anonymous.token = ""
	return anonymous.call("POST", "/v1/pairings", map[string]any{"code": code, "publicKey": key})
}

func (e env) advance(d time.Duration) { e.clock.Add(int64(d)) }

func (e env) jobs(kind string) []string {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT subject FROM idp_jobs WHERE kind = $1 ORDER BY id`, kind)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestP01PairingActivatesTheDevice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	kiosk := e.device("Kiosk A")
	code := e.pairingCode(kiosk.Id)
	if len(code.Code) != 9 || code.Code[4] != '-' || !code.ExpiresAt.Equal(today.Add(15*time.Minute)) {
		t.Fatalf("code = %+v", code)
	}

	paired := into[api.Pairing](t, e.pair(strings.ToLower(code.Code), publicKeyPEM(t, 2048)).expect(t, http.StatusCreated))
	if paired.DeviceId != kiosk.Id || paired.Subject != kiosk.Id.String() || paired.KeyId != "key-1" ||
		paired.Issuer != testIssuer || paired.ProjectId != testAudience {
		t.Fatalf("pairing = %+v", paired)
	}
	got := into[api.Device](t, e.call("GET", "/v1/devices/"+kiosk.Id.String(), nil).expect(t, http.StatusOK))
	if got.Status != api.DeviceStatusActive || got.Subject == nil || *got.Subject != paired.Subject || got.Version != 2 {
		t.Fatalf("device = %+v", got)
	}
	ev := last(t, e.outbox(store.TopicDevices), &orgv1.Device{})
	if ev.Status != orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE || ev.GetSubject() != paired.Subject {
		t.Fatalf("device event = %v", ev)
	}
	if len(e.devices.removed) != 0 {
		t.Fatalf("removed keys = %v", e.devices.removed)
	}
	e.pair(code.Code, publicKeyPEM(t, 2048)).expectProblem(t, http.StatusUnauthorized, "invalid_pairing_code")
	device := e
	device.token = idp.token(paired.Subject)
	device.call("GET", "/v1/devices", nil).expectProblem(t, http.StatusForbidden, "unknown_identity")
}

func TestP02ExpiredOrBlockedCodesAreRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	key := publicKeyPEM(t, 2048)
	late := e.pairingCode(e.device("Kiosk A").Id)
	e.advance(15 * time.Minute)
	e.pair(late.Code, key).expectProblem(t, http.StatusUnauthorized, "invalid_pairing_code")

	kiosk := e.device("Kiosk B")
	code := e.pairingCode(kiosk.Id)
	e.call("POST", "/v1/devices/"+kiosk.Id.String()+"/block", nil, etag(1)).expect(t, http.StatusOK)
	e.pair(code.Code, key).expectProblem(t, http.StatusUnauthorized, "invalid_pairing_code")
	if len(e.devices.machines) != 0 {
		t.Fatalf("machine users created: %v", e.devices.machines)
	}
}

func TestP03BadKeysAndProviderFailures(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	code := e.pairingCode(e.device("Kiosk A").Id)
	e.pair(code.Code, "not a key").expectProblem(t, http.StatusBadRequest, "validation")
	e.pair(code.Code, publicKeyPEM(t, 1024)).expectProblem(t, http.StatusBadRequest, "validation")

	e.devices.deviceErr = errors.New("connection refused")
	e.pair(code.Code, publicKeyPEM(t, 2048)).expectProblem(t, http.StatusBadGateway, "identity_provider_unavailable")
	e.devices.deviceErr = nil
	e.pair(code.Code, publicKeyPEM(t, 2048)).expect(t, http.StatusCreated)
}

func TestP04FailedAttemptsAreLimited(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	key := publicKeyPEM(t, 2048)
	for range 20 {
		e.pair("AAAA-AAAA", key).expectProblem(t, http.StatusUnauthorized, "invalid_pairing_code")
	}
	code := e.pairingCode(e.device("Kiosk A").Id)
	e.pair(code.Code, key).expectProblem(t, http.StatusTooManyRequests, "too_many_attempts")
	e.advance(time.Minute)
	e.pair("AAAA-AAAA", key).expectProblem(t, http.StatusUnauthorized, "invalid_pairing_code")
	e.pair(code.Code, key).expect(t, http.StatusCreated)
}

func TestP05ActiveDeviceIsPairedAgainWithANewKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	kiosk := e.device("Kiosk A")
	first := into[api.Pairing](t, e.pair(e.pairingCode(kiosk.Id).Code, publicKeyPEM(t, 2048)).expect(t, http.StatusCreated))
	again := into[api.Pairing](t, e.pair(e.pairingCode(kiosk.Id).Code, publicKeyPEM(t, 2048)).expect(t, http.StatusCreated))
	if again.Subject != first.Subject || again.KeyId != "key-2" || len(e.devices.machines) != 1 {
		t.Fatalf("first %+v, again %+v, machines %v", first, again, e.devices.machines)
	}
	if !slices.Equal(e.devices.removed, []string{"key-1"}) {
		t.Fatalf("removed keys = %v", e.devices.removed)
	}
	got := into[api.Device](t, e.call("GET", "/v1/devices/"+kiosk.Id.String(), nil).expect(t, http.StatusOK))
	if got.Status != api.DeviceStatusActive || got.Version != 3 {
		t.Fatalf("device = %+v", got)
	}
}

func TestP06CodesOnlyForPendingOrActiveDevicesWithPermission(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	_, _, production := admin.tree()
	kiosk := admin.device("Kiosk A")
	admin.pair(admin.pairingCode(kiosk.Id).Code, publicKeyPEM(t, 2048)).expect(t, http.StatusCreated)
	admin.call("POST", "/v1/devices/"+kiosk.Id.String()+"/retire", map[string]any{}, etag(2)).expect(t, http.StatusOK)
	admin.call("POST", "/v1/devices/"+kiosk.Id.String()+"/pairing-code", nil).
		expectProblem(t, http.StatusConflict, "invalid_device_transition")
	blocked := admin.device("Kiosk B")
	admin.call("POST", "/v1/devices/"+blocked.Id.String()+"/block", nil, etag(1)).expect(t, http.StatusOK)
	admin.call("POST", "/v1/devices/"+blocked.Id.String()+"/pairing-code", nil).
		expectProblem(t, http.StatusConflict, "device_blocked")

	worker := admin.person("Pracownik", nil)
	admin.employment(worker.Id, production.Id, "2026-01-01", nil, full())
	admin.login(worker.Id).call("POST", "/v1/devices/"+admin.device("Kiosk C").Id.String()+"/pairing-code", nil).
		expectProblem(t, http.StatusForbidden, "forbidden")
}

func TestP07BlockingAPairedDeviceDeactivatesItsAccount(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	manual, retiring, unpaired := e.device("Kiosk A"), e.device("Kiosk B"), e.device("Kiosk C")
	for _, d := range []api.Device{manual, retiring} {
		e.pair(e.pairingCode(d.Id).Code, publicKeyPEM(t, 2048)).expect(t, http.StatusCreated)
	}
	e.call("POST", "/v1/devices/"+manual.Id.String()+"/block", nil, etag(2)).expect(t, http.StatusOK)
	e.call("POST", "/v1/devices/"+unpaired.Id.String()+"/block", nil, etag(1)).expect(t, http.StatusOK)
	e.call("POST", "/v1/devices/"+retiring.Id.String()+"/retire", map[string]any{"until": today.Add(time.Minute)}, etag(2)).
		expect(t, http.StatusOK)
	later := store.New(e.pool, permissions.All, func() time.Time { return today.Add(2 * time.Minute) })
	if n, err := later.BlockRetiredDevices(context.Background()); err != nil || n != 1 {
		t.Fatalf("blocked %d, %v", n, err)
	}
	want := []string{manual.Id.String(), retiring.Id.String()}
	if got := e.jobs("deactivate_device"); !slices.Equal(got, want) {
		t.Fatalf("deactivation jobs = %v, want %v", got, want)
	}

	e.devices.deviceErr = errors.New("connection refused")
	e.process(e.devices)
	if got := e.jobs("deactivate_device"); len(got) != 2 {
		t.Fatalf("failed job dropped: %v", got)
	}
	e.devices.deviceErr = nil
	if _, err := e.pool.Exec(context.Background(), `UPDATE idp_jobs SET next_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
	e.process(e.devices)
	e.process(e.devices)
	if got := e.jobs("deactivate_device"); len(got) != 0 {
		t.Fatalf("jobs left: %v", got)
	}
	if slices.Sort(e.devices.deactivated); !slices.Equal(e.devices.deactivated, slices.Sorted(slices.Values(want))) {
		t.Fatalf("deactivated = %v", e.devices.deactivated)
	}
}
