package http

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

func backdateChanges(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT table_name FROM information_schema.columns
WHERE table_schema = current_schema() AND column_name = 'changed_at'`)
		if err != nil {
			return err
		}
		tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, table := range tables {
			if _, err := tx.Exec(ctx, `UPDATE `+pgx.Identifier{table}.Sanitize()+` SET changed_at = now() - interval '30 days'`); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestW01EverySourceTableStampsItsChanges(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, s := range store.Sources() {
		for _, table := range s.Tables {
			if table == "identities" {
				table = "persons"
			}
			var triggers int
			if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_trigger tg JOIN pg_proc p ON p.oid = tg.tgfoid
WHERE tg.tgrelid = $1::regclass AND p.proname = 'set_changed_at' AND NOT tg.tgisinternal`, table).Scan(&triggers); err != nil {
				t.Fatal(err)
			}
			if triggers != 1 {
				t.Errorf("%s (%s): %d set_changed_at triggers", s.Topic, table, triggers)
			}
		}
	}
}

func TestW02RepublishSincePublishesOnlyRecentChanges(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seed := emptyRedpanda(t)
	_, adm := admin(t, seed)
	e.activeKey()
	_, _, production := e.tree()
	anna := e.person("Anna", nil)
	bob := e.person("Bob", nil)
	e.employment(bob.Id, production.Id, "2026-01-01", nil, full())
	if err := e.store.AddIdentity(ctx, bob.Id, "bob-subject"); err != nil {
		t.Fatal(err)
	}
	backdateChanges(t, e.pool)
	if err := e.store.AddIdentity(ctx, anna.Id, "anna-subject"); err != nil {
		t.Fatal(err)
	}
	role := into[api.Role](t, e.call("POST", "/v1/roles", map[string]any{"name": "Nowa", "permissions": []string{"report.run"}}).
		expect(t, http.StatusCreated))
	if _, err := e.pool.Exec(ctx, `DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}

	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if err := events.RepublishCommand(ctx, e.pool, events.Kafka{Brokers: seed}, []string{"--since", since}, store.Sources(), store.EnsureTopics); err != nil {
		t.Fatal(err)
	}

	got := between(t, seed, nil, ends(t, adm))
	want := map[string]string{store.TopicPersons: anna.Id.String(), store.TopicIdentities: anna.Id.String(), store.TopicRoles: role.Id.String()}
	for topic, keys := range got {
		key, ok := want[topic]
		if !ok && len(keys) > 0 {
			t.Errorf("%s: %d keys republished outside the window", topic, len(keys))
			continue
		}
		if _, published := keys[key]; ok && (len(keys) != 1 || !published) {
			t.Errorf("%s: republished %d keys, want only %s", topic, len(keys), key)
		}
	}
}
