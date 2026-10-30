use adapters::copies::{self, Department, DepartmentData, Employment, EmploymentData, Versioned};
use engine::{
    DateRange, EmploymentId, Fte, FullTimeNorm, Minutes, PersonId, PolicyVersion, Temporal,
};
use jiff::civil::{self, date};
use sqlx::PgPool;
use sqlx::postgres::PgPoolOptions;
use testcontainers_modules::postgres::Postgres;
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{ContainerAsync, ImageExt};
use uuid::Uuid;

pub const YEAR: i16 = 2026;

pub async fn db() -> (ContainerAsync<Postgres>, PgPool) {
    let pg = Postgres::default().with_tag("18.6").start().await.unwrap();
    let port = pg.get_host_port_ipv4(5432).await.unwrap();
    let pool = PgPoolOptions::new()
        .connect(&format!(
            "postgres://postgres:postgres@127.0.0.1:{port}/postgres"
        ))
        .await
        .unwrap();
    adapters::MIGRATOR.run(&pool).await.unwrap();
    (pg, pool)
}

pub fn id(n: u128) -> Uuid {
    Uuid::from_u128(n)
}

pub fn v<T>(value: T) -> Versioned<T> {
    Versioned { version: 1, value }
}

pub fn sample_policy(monthly: bool) -> PolicyVersion {
    (0..)
        .flat_map(|i| synth::generate(synth::DEFAULT_SEED, i, YEAR).employments)
        .map(|e| e.policy.0[0].value.clone())
        .find(|p| (p.period.months == 1) == monthly)
        .unwrap()
}

pub async fn department(pool: &PgPool, id: Uuid, parent: Option<Uuid>, zone: Option<&str>) {
    let from = date(2000, 1, 1);
    let d = Department {
        id,
        data: DepartmentData {
            parent: Temporal::from(from, parent),
            time_zone: Temporal::from(from, zone.map(str::to_owned)),
        },
    };
    copies::upsert_departments(pool, &[v(d)]).await.unwrap();
}

pub async fn employment(pool: &PgPool, person: PersonId, employment: Uuid, department: Uuid) {
    let from = date(2020, 1, 1);
    copies::upsert_persons(pool, &[v(person)]).await.unwrap();
    let e = Employment {
        id: EmploymentId(employment),
        person,
        data: EmploymentData {
            department: Temporal::from(from, department),
            fte: Temporal::from(from, Fte::FULL),
            full_time_norm: Temporal::from(from, FullTimeNorm::default()),
            additional_hours_threshold: Temporal::from(from, Minutes(0)),
        },
    };
    copies::upsert_employments(pool, &[v(e)]).await.unwrap();
}

pub async fn policy(pool: &PgPool, policy: Uuid, content: &PolicyVersion) {
    sqlx::query("INSERT INTO policies (id, name, status) VALUES ($1, 'p', 'active')")
        .bind(policy)
        .execute(pool)
        .await
        .unwrap();
    sqlx::query(
        "INSERT INTO policy_versions (policy_id, valid_from, content) VALUES ($1, '2000-01-01', $2)",
    )
    .bind(policy)
    .bind(serde_json::to_value(content).unwrap())
    .execute(pool)
    .await
    .unwrap();
}

pub async fn assign(pool: &PgPool, kind: &str, target: Uuid, policy: Option<Uuid>, from: &str) {
    sqlx::query(
        "INSERT INTO policy_assignments (id, target_kind, target_id, policy_id, during)
         VALUES (gen_random_uuid(), $1, $2, $3, daterange($4::date, NULL))",
    )
    .bind(kind)
    .bind(target)
    .bind(policy)
    .bind(from)
    .execute(pool)
    .await
    .unwrap();
}

pub fn range(start: civil::Date, end: civil::Date) -> DateRange {
    DateRange { start, end }
}
