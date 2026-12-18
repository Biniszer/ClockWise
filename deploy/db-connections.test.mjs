import { test } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { stringify } from "yaml";

const script = fileURLToPath(new URL("./db-connections.mjs", import.meta.url));
const run = (input) => spawnSync(process.execPath, [script], { input });

const postgres = (parameters) =>
  stringify({ apiVersion: "acid.zalan.do/v1", kind: "postgresql", metadata: { name: "clockwise-pg" }, spec: { postgresql: { parameters } } });

const zitadelConfig = () =>
  stringify({
    apiVersion: "v1",
    kind: "ConfigMap",
    metadata: { name: "clockwise-zitadel-config-yaml" },
    data: { "zitadel-config-yaml": stringify({ Database: { Postgres: { MaxOpenConns: 10 } } }) },
  });

const zitadelDeployment = () =>
  stringify({
    apiVersion: "apps/v1",
    kind: "Deployment",
    metadata: { name: "clockwise-zitadel" },
    spec: { replicas: 1, template: { spec: { containers: [{ name: "zitadel" }] } } },
  });

const service = ({ name, budget, strategy }) =>
  stringify({
    apiVersion: "apps/v1",
    kind: "Deployment",
    metadata: { name },
    spec: {
      replicas: 1,
      ...(strategy === undefined ? {} : { strategy }),
      template: {
        spec: {
          containers: [
            {
              name,
              env: budget === undefined
                ? [{ name: "DATABASE_URL", value: "postgres://clockwise@clockwise-pg/db" }]
                : [
                    { name: "DATABASE_URL", value: "postgres://clockwise@clockwise-pg/db" },
                    { name: `${name.toUpperCase()}_DB_CONNECTIONS_MAX`, value: String(budget) },
                  ],
            },
          ],
        },
      },
    },
  });

const chart = (parts) => parts.join("---\n");

const base = () => [postgres({ max_connections: "100" }), zitadelConfig(), zitadelDeployment()];

test("rollout peak fits in max_connections", () => {
  const result = run(chart([...base(), service({ name: "absences", budget: 12 }), service({ name: "attendance", budget: 20 })]));
  assert.equal(result.status, 0);
  assert.ok(result.stdout.includes("of"));
  assert.ok(result.stdout.includes("postgres connections at rollout peak: 97 of 100"));
});

test("budget above max_connections fails", () => {
  const result = run(chart([...base(), service({ name: "absences", budget: 12 }), service({ name: "attendance", budget: 60 })]));
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("exceed"));
  assert.ok(result.stderr.includes("attendance"));
});

test("service without budget env fails", () => {
  const result = run(chart([...base(), service({ name: "absences" }), service({ name: "attendance", budget: 20 })]));
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("no *_DB_CONNECTIONS_MAX"));
});

test("maxSurge 0 shrinks the share", () => {
  const result = run(chart([...base(), service({ name: "absences", budget: 12, strategy: { rollingUpdate: { maxSurge: 0 } } }), service({ name: "attendance", budget: 20 })]));
  assert.equal(result.status, 0);
  assert.ok(result.stdout.includes("postgres connections at rollout peak: 85 of 100"));
});

test("missing max_connections fails", () => {
  const result = run(chart([postgres({ archive_timeout: "60s" }), zitadelConfig(), zitadelDeployment(), service({ name: "absences", budget: 12 })]));
  assert.equal(result.status, 1);
  assert.ok(result.stderr.includes("no max_connections in the postgresql resource"));
});