use engine::PolicyVersion;
use jiff::ToSpan;
use jiff::civil;
use jiff_sqlx::ToSqlx;
use sqlx::PgPool;
use sqlx::types::Json;
use uuid::Uuid;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Status {
    Active,
    Archived,
}

impl Status {
    pub fn code(self) -> &'static str {
        match self {
            Self::Active => "active",
            Self::Archived => "archived",
        }
    }

    fn parse(code: &str) -> Self {
        if code == "archived" {
            Self::Archived
        } else {
            Self::Active
        }
    }
}

#[derive(Debug, Clone)]
pub struct Summary {
    pub id: Uuid,
    pub name: String,
    pub status: Status,
}

#[derive(Debug, Clone)]
pub struct Version {
    pub valid_from: civil::Date,
    pub content: PolicyVersion,
}

#[derive(Debug, Clone)]
pub struct Detail {
    pub summary: Summary,
    pub versions: Vec<Version>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Target {
    Department(Uuid),
    Employment(Uuid),
}

impl Target {
    fn parts(self) -> (&'static str, Uuid) {
        match self {
            Self::Department(id) => ("department", id),
            Self::Employment(id) => ("employment", id),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Assignment {
    pub policy: Option<Uuid>,
    pub from: civil::Date,
    pub until: Option<civil::Date>,
}

#[derive(Debug, PartialEq, Eq)]
pub enum Refusal {
    PolicyNotFound,
    PolicyArchived,
    PolicyInUse,
    VersionExists,
    BeforeCurrent,
}

pub async fn create(pool: &PgPool, name: &str, first: &Version) -> sqlx::Result<Uuid> {
    let id = Uuid::now_v7();
    let mut tx = pool.begin().await?;
    sqlx::query!(
        "INSERT INTO policies (id, name, status) VALUES ($1, $2, 'active')",
        id,
        name
    )
    .execute(&mut *tx)
    .await?;
    sqlx::query!(
        "INSERT INTO policy_versions (policy_id, valid_from, content) VALUES ($1, $2, $3)",
        id,
        first.valid_from.to_sqlx() as _,
        Json(&first.content) as _,
    )
    .execute(&mut *tx)
    .await?;
    tx.commit().await?;
    Ok(id)
}

pub async fn list(pool: &PgPool, status: Option<Status>) -> sqlx::Result<Vec<Summary>> {
    let rows = sqlx::query!(
        "SELECT id, name, status FROM policies WHERE $1::text IS NULL OR status = $1 ORDER BY name, id",
        status.map(Status::code),
    )
    .fetch_all(pool)
    .await?;
    Ok(rows
        .into_iter()
        .map(|r| Summary {
            id: r.id,
            name: r.name,
            status: Status::parse(&r.status),
        })
        .collect())
}

pub async fn get(pool: &PgPool, id: Uuid) -> sqlx::Result<Option<Detail>> {
    let Some(policy) = sqlx::query!("SELECT name, status FROM policies WHERE id = $1", id)
        .fetch_optional(pool)
        .await?
    else {
        return Ok(None);
    };
    let versions = sqlx::query!(
        r#"SELECT valid_from AS "valid_from: jiff_sqlx::Date", content AS "content: Json<PolicyVersion>"
           FROM policy_versions WHERE policy_id = $1 ORDER BY valid_from"#,
        id
    )
    .fetch_all(pool)
    .await?;
    Ok(Some(Detail {
        summary: Summary {
            id,
            name: policy.name,
            status: Status::parse(&policy.status),
        },
        versions: versions
            .into_iter()
            .map(|v| Version {
                valid_from: v.valid_from.to_jiff(),
                content: v.content.0,
            })
            .collect(),
    }))
}

pub async fn add_version(
    pool: &PgPool,
    id: Uuid,
    version: &Version,
) -> sqlx::Result<Result<(), Refusal>> {
    let mut tx = pool.begin().await?;
    match status_for_update(&mut tx, id).await? {
        None => return Ok(Err(Refusal::PolicyNotFound)),
        Some(Status::Archived) => return Ok(Err(Refusal::PolicyArchived)),
        Some(Status::Active) => {}
    }
    let inserted = sqlx::query!(
        "INSERT INTO policy_versions (policy_id, valid_from, content) VALUES ($1, $2, $3)
         ON CONFLICT DO NOTHING",
        id,
        version.valid_from.to_sqlx() as _,
        Json(&version.content) as _,
    )
    .execute(&mut *tx)
    .await?
    .rows_affected();
    if inserted == 0 {
        return Ok(Err(Refusal::VersionExists));
    }
    crate::copies::all_persons_changed(&mut *tx, crate::copies::ChangeSource::Policy).await?;
    tx.commit().await?;
    Ok(Ok(()))
}

pub async fn archive(
    pool: &PgPool,
    id: Uuid,
    today: civil::Date,
) -> sqlx::Result<Result<(), Refusal>> {
    let mut tx = pool.begin().await?;
    if status_for_update(&mut tx, id).await?.is_none() {
        return Ok(Err(Refusal::PolicyNotFound));
    }
    let in_use = sqlx::query_scalar!(
        r#"SELECT EXISTS (
               SELECT 1 FROM policy_assignments
               WHERE policy_id = $1 AND during && daterange($2, NULL)
           ) AS "in_use!""#,
        id,
        today.to_sqlx() as _,
    )
    .fetch_one(&mut *tx)
    .await?;
    if in_use {
        return Ok(Err(Refusal::PolicyInUse));
    }
    sqlx::query!("UPDATE policies SET status = 'archived' WHERE id = $1", id)
        .execute(&mut *tx)
        .await?;
    tx.commit().await?;
    Ok(Ok(()))
}

pub async fn assign(
    pool: &PgPool,
    target: Target,
    policy: Option<Uuid>,
    from: civil::Date,
) -> sqlx::Result<Result<Vec<Assignment>, Refusal>> {
    let (kind, target_id) = target.parts();
    let mut tx = pool.begin().await?;
    sqlx::query!(
        "SELECT pg_advisory_xact_lock(hashtextextended($1::uuid::text, 0))",
        target_id
    )
    .execute(&mut *tx)
    .await?;
    if let Some(policy) = policy {
        match status_for_update(&mut tx, policy).await? {
            None => return Ok(Err(Refusal::PolicyNotFound)),
            Some(Status::Archived) => return Ok(Err(Refusal::PolicyArchived)),
            Some(Status::Active) => {}
        }
    }
    let current = sqlx::query!(
        r#"SELECT id, lower(during) AS "from!: jiff_sqlx::Date"
           FROM policy_assignments
           WHERE target_kind = $1 AND target_id = $2 AND upper_inf(during)"#,
        kind,
        target_id
    )
    .fetch_optional(&mut *tx)
    .await?;
    if let Some(current) = current {
        if from <= current.from.to_jiff() {
            return Ok(Err(Refusal::BeforeCurrent));
        }
        sqlx::query!(
            "UPDATE policy_assignments SET during = daterange(lower(during), $2) WHERE id = $1",
            current.id,
            from.to_sqlx() as _,
        )
        .execute(&mut *tx)
        .await?;
    }
    sqlx::query!(
        "INSERT INTO policy_assignments (id, target_kind, target_id, policy_id, during)
         VALUES ($1, $2, $3, $4, daterange($5, NULL))",
        Uuid::now_v7(),
        kind,
        target_id,
        policy,
        from.to_sqlx() as _,
    )
    .execute(&mut *tx)
    .await?;
    let out = timeline_in(&mut tx, target).await?;
    crate::copies::all_persons_changed(&mut *tx, crate::copies::ChangeSource::Policy).await?;
    tx.commit().await?;
    Ok(Ok(out))
}

pub async fn timeline(pool: &PgPool, target: Target) -> sqlx::Result<Vec<Assignment>> {
    let mut conn = pool.acquire().await?;
    timeline_in(&mut conn, target).await
}

async fn timeline_in(
    conn: &mut sqlx::PgConnection,
    target: Target,
) -> sqlx::Result<Vec<Assignment>> {
    let (kind, target_id) = target.parts();
    let rows = sqlx::query!(
        r#"SELECT policy_id, lower(during) AS "from!: jiff_sqlx::Date",
                  upper(during) AS "until: jiff_sqlx::Date"
           FROM policy_assignments WHERE target_kind = $1 AND target_id = $2
           ORDER BY lower(during)"#,
        kind,
        target_id
    )
    .fetch_all(conn)
    .await?;
    Ok(rows
        .into_iter()
        .map(|r| Assignment {
            policy: r.policy_id,
            from: r.from.to_jiff(),
            until: r.until.map(|u| u.to_jiff().saturating_sub(1.day())),
        })
        .collect())
}

async fn status_for_update(
    conn: &mut sqlx::PgConnection,
    id: Uuid,
) -> sqlx::Result<Option<Status>> {
    Ok(
        sqlx::query_scalar!("SELECT status FROM policies WHERE id = $1 FOR UPDATE", id)
            .fetch_optional(conn)
            .await?
            .map(|s| Status::parse(&s)),
    )
}
