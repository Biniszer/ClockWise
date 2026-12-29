package http

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/gen/permissions"
	orgv1 "github.com/Biniszer/clockwise/services/organization/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
	"github.com/Biniszer/clockwise/services/organization/migrations"
)

func (e env) badgeKeys(n int) []uuid.UUID {
	e.t.Helper()
	keys := store.BadgeKeys{}
	var ids []uuid.UUID
	for range n {
		id, seed, err := store.GenerateBadgeKey()
		if err != nil {
			e.t.Fatal(err)
		}
		parsed, err := store.ParseBadgeKeys(id.String() + ":" + seed)
		if err != nil {
			e.t.Fatal(err)
		}
		keys[id] = parsed[id]
		ids = append(ids, id)
	}
	e.store.WithBadgeKeys(keys)
	return ids
}

func (e env) activeKey() uuid.UUID {
	e.t.Helper()
	id := e.badgeKeys(1)[0]
	if _, err := e.store.ActivateBadgeKey(context.Background(), id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e env) publicKey(id uuid.UUID) ed25519.PublicKey {
	e.t.Helper()
	var key ed25519.PublicKey
	for _, p := range e.outbox(store.TopicBadgeKeys) {
		if p.key != id.String() {
			continue
		}
		k := last(e.t, []published{p}, &orgv1.BadgeKey{})
		key = k.PublicKey
	}
	if key == nil {
		e.t.Fatalf("no badge-keys event for %s", id)
	}
	return key
}

func verifyQR(t *testing.T, qr string, person, badge, key uuid.UUID, public ed25519.PublicKey) {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(qr)
	if err != nil || len(qr) != 151 || len(raw) != 113 {
		t.Fatalf("qr %q: %d chars, %d bytes, %v", qr, len(qr), len(raw), err)
	}
	if raw[0] != 1 || uuid.UUID(raw[1:17]) != person || uuid.UUID(raw[17:33]) != badge || uuid.UUID(raw[33:49]) != key {
		t.Fatalf("qr payload %x does not name person %s, badge %s, key %s", raw[:49], person, badge, key)
	}
	if !ed25519.Verify(public, raw[:49], raw[49:]) {
		t.Fatal("qr signature does not verify")
	}
}

func (e env) issue(person uuid.UUID, carrier string) api.Badge {
	e.t.Helper()
	return into[api.Badge](e.t, e.call("POST", "/v1/persons/"+person.String()+"/badges", map[string]any{"carrier": carrier}).
		expect(e.t, http.StatusCreated))
}

func TestO16IssuedBadgeCarriesASignedQR(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	key := e.activeKey()
	anna := e.person("Anna", nil)

	b := e.issue(anna.Id, "plastic")
	if b.Qr == nil || b.KeyId != key || b.Version != 1 || b.RevokedFrom != nil {
		t.Fatalf("badge = %+v", b)
	}
	verifyQR(t, *b.Qr, anna.Id, b.Id, key, e.publicKey(key))
	ev := last(t, e.outbox(store.TopicBadges), &orgv1.Badge{})
	if ev.Id != b.Id.String() || ev.PersonId != anna.Id.String() || ev.Carrier != orgv1.BadgeCarrier_BADGE_CARRIER_PLASTIC ||
		ev.Version != 1 || ev.RevokedFrom != nil || !ev.IssuedAt.AsTime().Equal(today) {
		t.Fatalf("badge event = %v", ev)
	}
}

func TestO17NewBadgeRevokesThePreviousOneOfTheCarrier(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.activeKey()
	anna := e.person("Anna", nil)
	phone := e.issue(anna.Id, "phone")
	first := e.issue(anna.Id, "plastic")
	second := e.issue(anna.Id, "plastic")

	list := into[api.BadgeList](t, e.call("GET", "/v1/persons/"+anna.Id.String()+"/badges", nil).expect(t, http.StatusOK))
	byID := map[uuid.UUID]api.Badge{}
	for _, b := range list.Items {
		byID[b.Id] = b
	}
	if old := byID[first.Id]; old.RevokedFrom == nil || !old.RevokedFrom.Equal(today) || old.Qr != nil || old.Version != 2 {
		t.Fatalf("first plastic = %+v", old)
	}
	if byID[second.Id].RevokedFrom != nil || byID[second.Id].Qr == nil || byID[phone.Id].RevokedFrom != nil {
		t.Fatalf("active badges = %+v", list.Items)
	}
	ps := e.outbox(store.TopicBadges)
	if len(ps) != 4 || ps[2].key != first.Id.String() || ps[3].key != second.Id.String() {
		t.Fatalf("badge events = %+v", ps)
	}
}

func TestO18RevocationCanReachBack(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.activeKey()
	anna := e.person("Anna", nil)
	b := e.issue(anna.Id, "plastic")
	if _, err := e.pool.Exec(context.Background(), `UPDATE badges SET issued_at = '2026-10-01T08:00:00Z' WHERE id = $1`, b.Id); err != nil {
		t.Fatal(err)
	}
	path := "/v1/badges/" + b.Id.String() + "/revoke"

	e.call("POST", path, map[string]any{"from": today.Add(24 * time.Hour)}, etag(1)).
		expectProblem(t, http.StatusUnprocessableEntity, "revocation_in_future")
	e.call("POST", path, map[string]any{"from": "2026-09-30T08:00:00Z"}, etag(1)).
		expectProblem(t, http.StatusUnprocessableEntity, "revocation_before_issue")
	yesterday := time.Date(2026, time.October, 30, 15, 0, 0, 0, time.UTC)
	revoked := into[api.Badge](t, e.call("POST", path, map[string]any{"from": yesterday}, etag(1)).expect(t, http.StatusOK))
	if revoked.RevokedFrom == nil || !revoked.RevokedFrom.Equal(yesterday) || revoked.Version != 2 {
		t.Fatalf("revoked = %+v", revoked)
	}
	if ev := last(t, e.outbox(store.TopicBadges), &orgv1.Badge{}); !ev.RevokedFrom.AsTime().Equal(yesterday) {
		t.Fatalf("event revoked from %v", ev.RevokedFrom.AsTime())
	}
	e.call("POST", path, map[string]any{}, etag(2)).expectProblem(t, http.StatusConflict, "badge_revoked")
	e.call("POST", path, map[string]any{}).expectProblem(t, http.StatusPreconditionRequired, "precondition_required")
}

func TestO19PhoneBadgeIsReturnedUntilReplaced(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	admin.activeKey()
	_, _, production := admin.tree()
	anna := admin.person("Anna", nil)
	admin.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	own := admin.login(anna.Id)

	first := into[api.Badge](t, own.call("POST", "/v1/me/phone-badge", nil).expect(t, http.StatusCreated))
	again := into[api.Badge](t, own.call("POST", "/v1/me/phone-badge", nil).expect(t, http.StatusOK))
	if again.Id != first.Id || again.Qr == nil || *again.Qr != *first.Qr || first.Carrier != api.BadgeCarrierPhone {
		t.Fatalf("first %+v, again %+v", first, again)
	}
	replaced := into[api.Badge](t, own.call("POST", "/v1/me/phone-badge/replace", nil).expect(t, http.StatusCreated))
	if replaced.Id == first.Id {
		t.Fatal("replace returned the old badge")
	}
	ps := admin.outbox(store.TopicBadges)
	if old := last(t, ps[len(ps)-2:len(ps)-1], &orgv1.Badge{}); old.Id != first.Id.String() || old.RevokedFrom == nil {
		t.Fatalf("old phone badge after replace = %v", old)
	}
	own.call("GET", "/v1/persons/"+anna.Id.String()+"/badges", nil).expectProblem(t, http.StatusForbidden, "forbidden")
}

func TestO20BadgesNeedBadgeManageInScope(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	admin.activeKey()
	company, _, production := admin.tree()
	warehouse := admin.department("Magazyn", "2025-01-01", &company.Id, nil)
	anna, bolek, hr, boss := admin.person("Anna", nil), admin.person("Bolek", nil), admin.person("Kadrowa", nil), admin.person("Kierownik", nil)
	admin.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	admin.employment(bolek.Id, warehouse.Id, "2026-01-01", nil, full())
	admin.grant(admin.employment(hr.Id, warehouse.Id, "2026-01-01", nil, full()).Id, hrRole, departments(warehouse.Id))
	admin.grant(admin.employment(boss.Id, production.Id, "2026-01-01", nil, full()).Id, managerRole, nil)

	staff := admin.login(hr.Id)
	staff.issue(bolek.Id, "plastic")
	staff.call("POST", "/v1/persons/"+anna.Id.String()+"/badges", map[string]any{"carrier": "plastic"}).
		expectProblem(t, http.StatusForbidden, "forbidden")
	admin.login(boss.Id).call("POST", "/v1/persons/"+anna.Id.String()+"/badges", map[string]any{"carrier": "plastic"}).
		expectProblem(t, http.StatusForbidden, "forbidden")
	staff.call("POST", "/v1/devices", map[string]any{"name": "Kiosk"}).expectProblem(t, http.StatusForbidden, "forbidden")
}

func TestO21KeyRotationKeepsOldBadgesVerifiable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	keys := e.badgeKeys(2)
	k1, k2 := keys[0], keys[1]
	if _, err := e.store.ActivateBadgeKey(ctx, k1); err != nil {
		t.Fatal(err)
	}
	anna, bolek := e.person("Anna", nil), e.person("Bolek", nil)
	old := e.issue(anna.Id, "plastic")
	if _, err := e.store.ActivateBadgeKey(ctx, k2); err != nil {
		t.Fatal(err)
	}
	if retired := last(t, e.outbox(store.TopicBadgeKeys)[1:2], &orgv1.BadgeKey{}); retired.Id != k1.String() ||
		retired.Status != orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_RETIRED {
		t.Fatalf("retired key event = %v", retired)
	}
	fresh := e.issue(bolek.Id, "plastic")
	if fresh.KeyId != k2 {
		t.Fatalf("new badge signed with %s, want %s", fresh.KeyId, k2)
	}
	listed := into[api.BadgeList](t, e.call("GET", "/v1/persons/"+anna.Id.String()+"/badges", nil).expect(t, http.StatusOK))
	verifyQR(t, *listed.Items[0].Qr, anna.Id, old.Id, k1, e.publicKey(k1))

	if _, err := e.store.RevokeBadgeKey(ctx, k2); err == nil {
		t.Fatal("revoking the active key succeeded")
	}
	if _, err := e.store.RevokeBadgeKey(ctx, k1); err != nil {
		t.Fatal(err)
	}
	if ev := last(t, e.outbox(store.TopicBadgeKeys), &orgv1.BadgeKey{}); ev.Id != k1.String() || ev.Status != orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_REVOKED {
		t.Fatalf("revoked key event = %v", ev)
	}
	listed = into[api.BadgeList](t, e.call("GET", "/v1/persons/"+anna.Id.String()+"/badges", nil).expect(t, http.StatusOK))
	if listed.Items[0].Qr != nil {
		t.Fatal("badge of a revoked key still has a QR")
	}
}

func TestO21SigningNeedsAnActiveKeyWithSeed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	anna := e.person("Anna", nil)
	e.call("POST", "/v1/persons/"+anna.Id.String()+"/badges", map[string]any{"carrier": "plastic"}).
		expectProblem(t, http.StatusConflict, "no_signing_key")
	e.activeKey()
	if err := store.New(e.pool, permissions.All, time.Now).CheckBadgeKeys(context.Background()); err == nil {
		t.Fatal("active key without seed passed the start check")
	}
	if err := e.store.CheckBadgeKeys(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestO22DeviceLifecycle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	pending := into[api.Device](t, e.call("POST", "/v1/devices", map[string]any{"name": "Kiosk A"}).expect(t, http.StatusCreated))
	if pending.Status != api.DeviceStatusPending || pending.Version != 1 {
		t.Fatalf("device = %+v", pending)
	}
	base := "/v1/devices/" + pending.Id.String()
	e.call("POST", base+"/retire", map[string]any{}, etag(1)).expectProblem(t, http.StatusConflict, "invalid_device_transition")
	e.call("POST", base+"/block", nil, etag(1)).expect(t, http.StatusOK)
	e.call("POST", base+"/block", nil, etag(2)).expectProblem(t, http.StatusConflict, "device_blocked")

	kiosk := into[api.Device](t, e.call("POST", "/v1/devices", map[string]any{"name": "Kiosk B"}).expect(t, http.StatusCreated))
	if _, err := e.pool.Exec(context.Background(), `UPDATE devices SET status = 'active' WHERE id = $1`, kiosk.Id); err != nil {
		t.Fatal(err)
	}
	path := "/v1/devices/" + kiosk.Id.String()
	e.call("POST", path+"/retire", map[string]any{"until": today}, etag(1)).
		expectProblem(t, http.StatusUnprocessableEntity, "retirement_not_in_future")
	retiring := into[api.Device](t, e.call("POST", path+"/retire", map[string]any{"until": today.Add(time.Minute)}, etag(1)).expect(t, http.StatusOK))
	if retiring.Status != api.DeviceStatusRetiring || retiring.RetiringUntil == nil || !retiring.RetiringUntil.Equal(today.Add(time.Minute)) ||
		retiring.RetiringFrom == nil || !retiring.RetiringFrom.Equal(today) {
		t.Fatalf("retiring = %+v", retiring)
	}
	if ev := last(t, e.outbox(store.TopicDevices), &orgv1.Device{}); ev.RetiringFrom == nil || !ev.RetiringFrom.AsTime().Equal(today) {
		t.Fatalf("retiring event = %v", ev)
	}
	defaulted := into[api.Device](t, e.call("POST", "/v1/devices", map[string]any{"name": "Kiosk C"}).expect(t, http.StatusCreated))
	if _, err := e.pool.Exec(context.Background(), `UPDATE devices SET status = 'active' WHERE id = $1`, defaulted.Id); err != nil {
		t.Fatal(err)
	}
	later := into[api.Device](t, e.call("POST", "/v1/devices/"+defaulted.Id.String()+"/retire", map[string]any{}, etag(1)).expect(t, http.StatusOK))
	if !later.RetiringUntil.Equal(today.Add(72 * time.Hour)) {
		t.Fatalf("default retirement until %v", later.RetiringUntil)
	}

	if n, err := e.access.BlockRetiredDevices(context.Background()); err != nil || n != 0 {
		t.Fatalf("blocked %d before the deadline, %v", n, err)
	}
	afterDeadline := store.New(e.pools[migrations.AccessRole], permissions.All, func() time.Time { return today.Add(2 * time.Minute) })
	if n, err := afterDeadline.BlockRetiredDevices(context.Background()); err != nil || n != 1 {
		t.Fatalf("blocked %d after the deadline, %v", n, err)
	}
	if got := into[api.Device](t, e.call("GET", path, nil).expect(t, http.StatusOK)); got.Status != api.DeviceStatusBlocked || got.RetiringUntil != nil || got.RetiringFrom != nil {
		t.Fatalf("after deadline = %+v", got)
	}
	ev := last(t, e.outbox(store.TopicDevices), &orgv1.Device{})
	if ev.Id != kiosk.Id.String() || ev.Status != orgv1.DeviceStatus_DEVICE_STATUS_BLOCKED || ev.RetiringUntil != nil || ev.RetiringFrom != nil {
		t.Fatalf("device event = %v", ev)
	}
	renamed := into[api.Device](t, e.call("PUT", "/v1/devices/"+defaulted.Id.String()+"/name", map[string]any{"name": "Hala 2"}, etag(2)).expect(t, http.StatusOK))
	if renamed.Name != "Hala 2" || renamed.Status != api.DeviceStatusRetiring {
		t.Fatalf("renamed = %+v", renamed)
	}
	page := into[api.DevicePage](t, e.call("GET", "/v1/devices?limit=2", nil).expect(t, http.StatusOK))
	if len(page.Items) != 2 || page.NextCursor == nil {
		t.Fatalf("first page = %+v", page)
	}
}

func TestO23DeletingAPersonTombstonesTheBadges(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.activeKey()
	old := e.department("Stara firma", "2000-01-01", nil, ptr("Europe/Warsaw"))
	gone := e.person("Dawna", nil)
	end := "2015-06-30"
	e.employment(gone.Id, old.Id, "2010-01-01", &end, full())
	var ids []string
	for _, carrier := range []organization.Carrier{organization.CarrierPlastic, organization.CarrierPhone} {
		b, err := e.store.IssueBadge(context.Background(), gone.Id, carrier)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, b.ID.String())
	}

	e.call("DELETE", "/v1/persons/"+gone.Id.String(), nil, etag(1)).expect(t, http.StatusNoContent)
	e.finishDeletions()
	tombstones := map[string]bool{}
	for _, p := range e.outbox(store.TopicBadges) {
		if p.payload == nil {
			tombstones[p.key] = true
		}
	}
	if !tombstones[ids[0]] || !tombstones[ids[1]] || len(tombstones) != 2 {
		t.Fatalf("badge tombstones = %v", tombstones)
	}
}

func TestO27BadgeKeysShowStateAndValidBadges(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	key := admin.activeKey()
	company, _, production := admin.tree()
	warehouse := admin.department("Magazyn", "2025-01-01", &company.Id, nil)
	anna, hr, boss := admin.person("Anna", nil), admin.person("Kadrowa", nil), admin.person("Kierownik", nil)
	admin.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	admin.grant(admin.employment(hr.Id, warehouse.Id, "2026-01-01", nil, full()).Id, hrRole, departments(warehouse.Id))
	admin.grant(admin.employment(boss.Id, production.Id, "2026-01-01", nil, full()).Id, managerRole, nil)
	admin.issue(anna.Id, "plastic")
	admin.issue(anna.Id, "plastic")

	keys := into[api.BadgeKeyList](t, admin.login(hr.Id).call("GET", "/v1/badge-keys", nil).expect(t, http.StatusOK))
	if len(keys.Items) != 1 || keys.Items[0].Id != key || keys.Items[0].Status != api.BadgeKeyStatusActive || keys.Items[0].ValidBadges != 1 {
		t.Fatalf("keys = %+v", keys)
	}
	admin.login(boss.Id).call("GET", "/v1/badge-keys", nil).expectProblem(t, http.StatusForbidden, "forbidden")
}
