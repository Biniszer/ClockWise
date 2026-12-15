package http

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestO26BadgePrintSkipsPersonsWithoutABadgeAndChecksScope(t *testing.T) {
	t.Parallel()
	admin := newEnv(t)
	admin.activeKey()
	company, plant, production := admin.tree()
	warehouse := admin.department("Magazyn", "2025-01-01", &company.Id, nil)
	anna, bolek, cyryl, hr := admin.person("Anna", nil), admin.person("Bolek", nil), admin.person("Cyryl", nil), admin.person("Kadrowa", nil)
	admin.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	admin.employment(bolek.Id, production.Id, "2026-01-01", nil, full())
	admin.employment(cyryl.Id, plant.Id, "2026-01-01", nil, full())
	admin.grant(admin.employment(hr.Id, warehouse.Id, "2026-01-01", nil, full()).Id, hrRole, departments(warehouse.Id))
	issued := admin.issue(anna.Id, "plastic")
	admin.issue(cyryl.Id, "plastic")

	printBadges := func(e env, body map[string]any, status int, skipped string) {
		t.Helper()
		r := e.call("POST", "/v1/badges/print", body).expect(t, status)
		if status == http.StatusOK && (!bytes.HasPrefix(r.body, []byte("%PDF-")) || r.header.Get("X-Badges-Skipped") != skipped ||
			r.header.Get("Content-Type") != "application/pdf") {
			t.Fatalf("%v: skipped %q, type %q", body, r.header.Get("X-Badges-Skipped"), r.header.Get("Content-Type"))
		}
	}
	printBadges(admin, map[string]any{"personIds": []uuid.UUID{anna.Id, bolek.Id}, "layout": "a4"}, http.StatusOK, "1")
	printBadges(admin, map[string]any{"departmentId": plant.Id, "includeSubtree": true, "layout": "card"}, http.StatusOK, "1")
	printBadges(admin, map[string]any{"departmentId": plant.Id, "layout": "card"}, http.StatusOK, "0")
	admin.call("POST", "/v1/badges/print", map[string]any{"personIds": []uuid.UUID{bolek.Id}, "layout": "a4"}).
		expectProblem(t, http.StatusUnprocessableEntity, "no_badges")
	admin.call("POST", "/v1/badges/print", map[string]any{"personIds": []uuid.UUID{anna.Id}, "departmentId": plant.Id, "layout": "a4"}).
		expectProblem(t, http.StatusBadRequest, "validation")
	admin.login(hr.Id).call("POST", "/v1/badges/print", map[string]any{"personIds": []uuid.UUID{anna.Id}, "layout": "a4"}).
		expectProblem(t, http.StatusForbidden, "forbidden")

	cards, skipped, err := admin.store.BadgeCards(context.Background(), []uuid.UUID{anna.Id, bolek.Id})
	if err != nil || skipped != 1 || len(cards) != 1 || cards[0].QR != *issued.Qr || cards[0].LastName != "Anna" {
		t.Fatalf("cards = %+v, skipped %d, %v", cards, skipped, err)
	}
}
