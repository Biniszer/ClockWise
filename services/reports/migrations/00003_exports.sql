-- +goose Up
CREATE TABLE export_templates (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    definition jsonb NOT NULL,
    version bigint NOT NULL DEFAULT 1
);

CREATE TABLE exports (
    id uuid PRIMARY KEY,
    template_id uuid NOT NULL,
    template_name text NOT NULL,
    definition jsonb NOT NULL,
    period_containing date NOT NULL,
    filters jsonb NOT NULL,
    author_id uuid NOT NULL,
    created_at timestamptz NOT NULL,
    path text NOT NULL,
    item_count bigint NOT NULL,
    corrects uuid REFERENCES exports (id),
    closings jsonb NOT NULL
);
CREATE INDEX exports_scope ON exports (template_id, period_containing, created_at DESC);

-- +goose Down
DROP TABLE exports, export_templates;
