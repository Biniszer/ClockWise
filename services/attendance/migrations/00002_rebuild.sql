-- +goose Up
CREATE TABLE consumer_rebuilds (
    topic text NOT NULL,
    partition integer NOT NULL,
    target bigint NOT NULL,
    PRIMARY KEY (topic, partition)
);
CREATE UNLOGGED TABLE rebuild_keys (
    topic text NOT NULL,
    key bytea NOT NULL,
    PRIMARY KEY (topic, key)
);

-- +goose Down
DROP TABLE rebuild_keys, consumer_rebuilds;
