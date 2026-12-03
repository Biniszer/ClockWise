#![allow(clippy::print_stdout, reason = "progress goes to stdout")]

use std::error::Error;
use std::time::Instant;

use futures_util::TryStreamExt;
use sqlx::postgres::{PgConnection, PgPoolOptions};
use sqlx::{Connection, PgPool};

const BATCH: u64 = 1_000;

const ATTENDANCE_EVENTS: &str = "SELECT id, person_id, kind, at, at, at + interval '1 second',
        CASE WHEN remote THEN 'mobile' ELSE 'kiosk' END, remote,
        CASE WHEN remote THEN NULL ELSE md5('device' || (abs(hashtext(person_id::text)) % 500))::uuid END,
        md5('badge' || person_id)::uuid, 'c10c0000-0000-0000-0000-00000000b4d6'::uuid,
        CASE WHEN uncertain THEN '{uncertain_time}'::text[] ELSE '{}'::text[] END,
        version, at + interval '1 second'
    FROM attendance_events_copy";

const PERSONS: &str = "SELECT id,
        (ARRAY['Anna', 'Maria', 'Katarzyna', 'Małgorzata', 'Agnieszka',
               'Piotr', 'Krzysztof', 'Andrzej', 'Tomasz', 'Paweł'])[1 + abs(hashtext(id::text || 'first')) % 10],
        (ARRAY['Nowak', 'Wójcik', 'Kowalczyk', 'Mazur', 'Krawczyk',
               'Kaczmarek', 'Zając', 'Król', 'Wróbel', 'Dudek'])[1 + abs(hashtext(id::text || 'last')) % 10],
        NULL::text, upper(left(md5(id::text), 12)), version
    FROM persons_copy";

const DEPARTMENTS: &str = "SELECT id, 'Dział ' || upper(left(md5(id::text), 4)),
        (data->'parent'->0->>'from')::date,
        (SELECT jsonb_object_agg(k, (SELECT jsonb_agg(e - 'until' ORDER BY n)
                                     FROM jsonb_array_elements(v) WITH ORDINALITY s(e, n)))
         FROM jsonb_each(data) a(k, v)),
        version
    FROM departments_copy";

const EMPLOYMENTS: &str = "SELECT id, person_id, (data->'department'->0->>'from')::date, NULL::date,
        (SELECT jsonb_object_agg(k, (SELECT jsonb_agg(jsonb_build_object('from', e->'from', 'value',
                    CASE k WHEN 'fte' THEN jsonb_build_object('fraction', e->'value')
                           WHEN 'fullTimeNorm' THEN jsonb_build_object('dailyMinutes', e->'value'->'daily',
                                                                       'weeklyMinutes', e->'value'->'weekly')
                           ELSE e->'value' END) ORDER BY n)
                                     FROM jsonb_array_elements(v) WITH ORDINALITY s(e, n)))
         FROM jsonb_each(data) a(k, v)),
        version
    FROM employments_copy";

const HOLIDAYS: &str = "SELECT year, jsonb_agg(jsonb_build_object('date', date, 'name',
            coalesce(fixed, (ARRAY['Wielkanoc', 'Poniedziałek Wielkanocny', 'Zielone Świątki', 'Boże Ciało'])[movable]))
            ORDER BY date), max(version)
    FROM (SELECT date, version, fixed, extract(year FROM date)::int AS year,
                 row_number() OVER (PARTITION BY extract(year FROM date), fixed IS NULL ORDER BY date)::int AS movable
          FROM (SELECT date, version, CASE to_char(date, 'MM-DD')
                    WHEN '01-01' THEN 'Nowy Rok' WHEN '01-06' THEN 'Święto Trzech Króli'
                    WHEN '05-01' THEN 'Święto Pracy' WHEN '05-03' THEN 'Święto Konstytucji 3 Maja'
                    WHEN '08-15' THEN 'Wniebowzięcie Najświętszej Maryi Panny'
                    WHEN '11-01' THEN 'Wszystkich Świętych' WHEN '11-11' THEN 'Narodowe Święto Niepodległości'
                    WHEN '12-24' THEN 'Wigilia Bożego Narodzenia'
                    WHEN '12-25' THEN 'Boże Narodzenie (pierwszy dzień)'
                    WHEN '12-26' THEN 'Boże Narodzenie (drugi dzień)' END AS fixed
                FROM holidays_copy) d) h
    GROUP BY year";

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let people: u64 = args.first().map_or(Ok(400), |a| a.parse())?;
    let first: i16 = args.get(1).map_or(Ok(2026), |a| a.parse())?;
    let last: i16 = args.get(2).map_or(Ok(first), |a| a.parse())?;
    let pool = PgPoolOptions::new()
        .max_connections(1)
        .connect(&std::env::var("DATABASE_URL")?)
        .await?;
    let attendance = owner(
        "ATTENDANCE_DATABASE_URL",
        "SELECT EXISTS (SELECT 1 FROM attendance_events)",
    )
    .await?;
    let organization = owner(
        "ORGANIZATION_DATABASE_URL",
        "SELECT EXISTS (SELECT 1 FROM departments)",
    )
    .await?;

    let started = Instant::now();
    let mut next = 0;
    while next < people {
        let end = (next + BATCH).min(people);
        let batch: Vec<_> = (next..end)
            .map(|i| {
                (
                    synth::person_id(i),
                    synth::generate_years(synth::DEFAULT_SEED, i, first..=last),
                )
            })
            .collect();
        let refs: Vec<_> = batch.iter().map(|(p, input)| (*p, input)).collect();
        let mut tx = pool.begin().await?;
        adapters::fixtures::insert(&mut tx, &refs).await?;
        tx.commit().await?;
        next = end;
        println!(
            "{next:>7} / {people} people, {:.0} s",
            started.elapsed().as_secs_f64()
        );
    }
    vacuum(&mut *pool.acquire().await?).await?;

    if let Some(mut to) = attendance {
        let mut tx = to.begin().await?;
        sqlx::raw_sql("ALTER TABLE attendance_events DISABLE TRIGGER attendance_events_changed_at")
            .execute(&mut *tx)
            .await?;
        let rows = stream(&pool, &mut tx, ATTENDANCE_EVENTS, "attendance_events").await?;
        sqlx::raw_sql("ALTER TABLE attendance_events ENABLE TRIGGER attendance_events_changed_at")
            .execute(&mut *tx)
            .await?;
        tx.commit().await?;
        println!(
            "attendance: {rows} events, {:.0} s",
            started.elapsed().as_secs_f64()
        );
        vacuum(&mut to).await?;
    }

    if let Some(mut to) = organization {
        let mut tx = to.begin().await?;
        for (select, table) in [
            (
                PERSONS,
                "persons (id, first_name, last_name, email, employee_number, version)",
            ),
            (
                DEPARTMENTS,
                "departments (id, name, start_date, axes, version)",
            ),
            (
                EMPLOYMENTS,
                "employments (id, person_id, start_date, end_date, axes, version)",
            ),
            (HOLIDAYS, "holidays (year, days, version)"),
        ] {
            let rows = stream(&pool, &mut tx, select, table).await?;
            println!("organization: {rows} rows into {table}");
        }
        tx.commit().await?;
        println!("organization: {:.0} s", started.elapsed().as_secs_f64());
        vacuum(&mut to).await?;
    }
    Ok(())
}

async fn owner(var: &str, seeded: &'static str) -> Result<Option<PgConnection>, Box<dyn Error>> {
    let Ok(url) = std::env::var(var) else {
        return Ok(None);
    };
    let mut conn = PgConnection::connect(&url).await?;
    let seeded: bool = sqlx::query_scalar(seeded).fetch_one(&mut conn).await?;
    if seeded {
        return Err(format!("{var}: database already has data; seed a fresh instance").into());
    }
    Ok(Some(conn))
}

async fn stream(
    from: &PgPool,
    to: &mut PgConnection,
    select: &str,
    into: &str,
) -> Result<u64, Box<dyn Error>> {
    let mut source = from.acquire().await?;
    let mut chunks = source
        .copy_out_raw(&format!("COPY ({select}) TO STDOUT (FORMAT binary)"))
        .await?;
    let mut sink = to
        .copy_in_raw(&format!("COPY {into} FROM STDIN (FORMAT binary)"))
        .await?;
    while let Some(chunk) = chunks.try_next().await? {
        sink.send(chunk).await?;
    }
    Ok(sink.finish().await?)
}

async fn vacuum(conn: &mut PgConnection) -> Result<(), sqlx::Error> {
    sqlx::raw_sql("VACUUM (ANALYZE)")
        .execute(conn)
        .await
        .map(|_| ())
}
