#![allow(clippy::print_stdout, reason = "the report goes to stdout")]

use std::error::Error;
use std::time::{Duration, Instant};

use adapters::consumers::{
    self, ATTENDANCE_EVENTS, DEPARTMENTS, EMPLOYMENTS, HOLIDAYS, IDENTITIES, PERSONS,
    ROLE_ASSIGNMENTS, ROLES,
};
use adapters::proto::clockwise::attendance::v1 as att;
use adapters::proto::clockwise::common::v1 as common;
use adapters::proto::clockwise::organization::v1 as org;
use jiff::ToSpan;
use jiff::civil::{Date, date};
use prost::Message;
use rdkafka::producer::FutureRecord;
use sqlx::postgres::PgPoolOptions;
use testcontainers_modules::postgres::Postgres;
use testcontainers_modules::testcontainers::core::{IntoContainerPort, WaitFor};
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{GenericImage, ImageExt};
use uuid::Uuid;

const DEPARTMENT_COUNT: u64 = 500;
const START: Date = date(2024, 1, 1);

type Events = Vec<(String, Vec<u8>)>;

struct Rng(u64);

impl Rng {
    fn below(&mut self, n: u64) -> u64 {
        self.0 ^= self.0 << 13;
        self.0 ^= self.0 >> 7;
        self.0 ^= self.0 << 17;
        self.0 % n
    }
}

fn pb(d: Date) -> Option<common::Date> {
    Some(common::Date {
        year: i32::from(d.year()),
        month: i32::from(d.month()),
        day: i32::from(d.day()),
    })
}

fn department_id(n: u64) -> Uuid {
    Uuid::from_u64_pair(1, n)
}

fn departments() -> Events {
    let root = department_id(0);
    let reorganised = START.checked_add(1.year()).unwrap_or(START);
    let mut out = Vec::new();
    for n in 0..DEPARTMENT_COUNT {
        let id = department_id(n);
        let parent = (n > 0).then(|| department_id((n - 1) / 10).to_string());
        let mut d = org::Department {
            id: id.to_string(),
            name: format!("Dział {n}"),
            start_date: pb(START),
            parent: vec![org::ParentEntry {
                from: pb(START),
                parent_id: parent,
            }],
            time_zone: vec![org::TimeZoneEntry {
                from: pb(START),
                time_zone: (n == 0).then(|| "Europe/Warsaw".to_owned()),
            }],
            version: 1,
        };
        out.push((id.to_string(), d.encode_to_vec()));
        if n > 0 && n % 2 == 0 {
            d.parent.push(org::ParentEntry {
                from: pb(reorganised),
                parent_id: Some(root.to_string()),
            });
            d.version = 2;
            out.push((id.to_string(), d.encode_to_vec()));
        }
    }
    out
}

fn people(rng: &mut Rng, count: u64) -> (Events, Events) {
    let (mut persons, mut employments) = (Vec::new(), Vec::new());
    for p in 0..count {
        let person = Uuid::from_u64_pair(2, p);
        persons.push((
            person.to_string(),
            org::Person {
                id: person.to_string(),
                first_name: "Imię".to_owned(),
                last_name: format!("Nazwisko {p}"),
                version: 1,
                ..Default::default()
            }
            .encode_to_vec(),
        ));
        let two = rng.below(10) < 3;
        let count: u64 = if two { 2 } else { 1 };
        for e in 0..count {
            let id = Uuid::from_u64_pair(3, p * 2 + e);
            let start = START
                .checked_add(i64::try_from(rng.below(365)).unwrap_or(0).days())
                .unwrap_or(START);
            let mut emp = org::Employment {
                id: id.to_string(),
                person_id: person.to_string(),
                start_date: pb(start),
                end_date: None,
                department: vec![org::DepartmentEntry {
                    from: pb(start),
                    department_id: department_id(rng.below(DEPARTMENT_COUNT)).to_string(),
                }],
                fte: vec![org::FteEntry {
                    from: pb(start),
                    fte: Some(common::Fte {
                        numerator: 1,
                        denominator: if two { 2 } else { 1 },
                    }),
                }],
                full_time_norm: vec![org::FullTimeNormEntry {
                    from: pb(start),
                    daily_minutes: 480,
                    weekly_minutes: 2400,
                }],
                additional_hours_threshold: vec![org::ThresholdEntry {
                    from: pb(start),
                    minutes: None,
                }],
                version: 1,
            };
            employments.push((id.to_string(), emp.encode_to_vec()));
            let moved = start.checked_add(1.year()).unwrap_or(start);
            emp.department.push(org::DepartmentEntry {
                from: pb(moved),
                department_id: department_id(rng.below(DEPARTMENT_COUNT)).to_string(),
            });
            emp.version = 2;
            employments.push((id.to_string(), emp.encode_to_vec()));
            let changed = start.checked_add(2.years()).unwrap_or(start);
            emp.full_time_norm.push(org::FullTimeNormEntry {
                from: pb(changed),
                daily_minutes: 420,
                weekly_minutes: 2100,
            });
            emp.version = 3;
            employments.push((id.to_string(), emp.encode_to_vec()));
        }
    }
    (persons, employments)
}

fn holidays() -> Events {
    (START.year()..START.year() + 3)
        .map(|year| {
            let days = [
                (1, 1),
                (5, 1),
                (5, 3),
                (8, 15),
                (11, 1),
                (11, 11),
                (12, 25),
                (12, 26),
            ]
            .into_iter()
            .map(|(m, d)| org::Holiday {
                date: pb(date(year, m, d)),
                name: "Święto".to_owned(),
            })
            .collect();
            let message = org::Holidays {
                year: i32::from(year),
                days,
                version: 1,
            };
            (year.to_string(), message.encode_to_vec())
        })
        .collect()
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    let port = std::net::TcpListener::bind("127.0.0.1:0")?
        .local_addr()?
        .port();
    let _redpanda = GenericImage::new("redpandadata/redpanda", "v26.2.6")
        .with_wait_for(WaitFor::message_on_stderr("Successfully started Redpanda"))
        .with_mapped_port(port, 9092.tcp())
        .with_cmd([
            "redpanda".to_owned(),
            "start".to_owned(),
            "--mode=dev-container".to_owned(),
            "--smp=2".to_owned(),
            "--kafka-addr=0.0.0.0:9092".to_owned(),
            format!("--advertise-kafka-addr=127.0.0.1:{port}"),
        ])
        .start()
        .await?;
    let brokers = format!("127.0.0.1:{port}");
    let pg = Postgres::default()
        .with_tag("18.6")
        .with_cmd(["-c", "shared_buffers=1GB", "-c", "max_wal_size=4GB"])
        .start()
        .await?;
    let pg_port = pg.get_host_port_ipv4(5432).await?;
    let pool = PgPoolOptions::new()
        .max_connections(8)
        .connect(&format!(
            "postgres://postgres:postgres@127.0.0.1:{pg_port}/postgres"
        ))
        .await?;
    adapters::MIGRATOR.run(&pool).await?;

    let people_count: u64 = std::env::args()
        .skip(1)
        .find(|a| a != "--bench")
        .map_or(Ok(100_000), |a| a.parse())?;
    let mut rng = Rng(0x9E37_79B9_7F4A_7C15);
    let (persons, employments) = people(&mut rng, people_count);
    let nothing = || vec![(Uuid::nil().to_string(), Vec::new())];
    let topics = [
        (PERSONS, persons),
        (EMPLOYMENTS, employments),
        (DEPARTMENTS, departments()),
        (HOLIDAYS, holidays()),
        (IDENTITIES, nothing()),
        (ROLES, nothing()),
        (ROLE_ASSIGNMENTS, nothing()),
    ];
    let producer = infra::events::producer(&brokers)?;
    let produced = Instant::now();
    for (topic, events) in &topics {
        for chunk in events.chunks(10_000) {
            let mut pending = Vec::with_capacity(chunk.len());
            for (key, payload) in chunk {
                let mut record = FutureRecord::to(topic).key(key.as_bytes());
                if !payload.is_empty() {
                    record = record.payload(payload.as_slice());
                }
                pending.push(producer.send_result(record).map_err(|(e, _)| e)?);
            }
            for delivery in pending {
                delivery.await?.map_err(|(e, _)| e)?;
            }
        }
    }
    let organization: usize = topics.iter().map(|(_, e)| e.len()).sum();
    let punches = produce_attendance(&producer, people_count).await?;
    println!(
        "replay — {people_count} people, 3 years: {organization} organization events, {punches} attendance events (produced in {:.0} s)",
        produced.elapsed().as_secs_f64()
    );

    let (stop_tx, stop) = tokio::sync::watch::channel(false);
    let started = Instant::now();
    let (checks, tasks) = consumers::start(&pool, &brokers, &stop);
    let mut done: Vec<Option<Duration>> = vec![None; checks.len()];
    while done.iter().any(Option::is_none) {
        for (i, (_, check)) in checks.iter().enumerate() {
            if done[i].is_none() && check().await.is_ok() {
                done[i] = Some(started.elapsed());
            }
        }
        tokio::time::sleep(Duration::from_millis(200)).await;
    }
    let all = started.elapsed().as_secs_f64();
    let _ = stop_tx.send(true);
    for t in tasks {
        t.await?;
    }
    let size: String = sqlx::query_scalar(
        "SELECT pg_size_pretty(pg_total_relation_size('attendance_events_copy'))",
    )
    .fetch_one(&pool)
    .await?;

    println!(
        "{:<28} {:>11} {:>9} {:>12}",
        "topic", "events", "s", "events/s"
    );
    let counts = topics
        .iter()
        .map(|(topic, events)| (*topic, events.len()))
        .chain(std::iter::once((ATTENDANCE_EVENTS, punches)));
    for ((topic, events), took) in counts.zip(&done) {
        let s = took.map_or(all, |d| d.as_secs_f64());
        #[allow(clippy::cast_precision_loss, reason = "report only")]
        let rate = events as f64 / s;
        println!("{topic:<28} {events:>11} {s:>9.1} {rate:>12.0}");
    }
    println!("full replay: {all:.1} s, attendance_events_copy: {size}");
    Ok(())
}

fn kind(k: engine::AttendanceEventKind) -> att::AttendanceEventKind {
    use att::AttendanceEventKind as K;
    use engine::AttendanceEventKind as E;
    match k {
        E::In => K::In,
        E::Out => K::Out,
        E::PrivateOut => K::PrivateOut,
        E::PrivateReturn => K::PrivateReturn,
        E::BusinessOut => K::BusinessOut,
        E::BusinessReturn => K::BusinessReturn,
        E::BreakStart => K::BreakStart,
        E::BreakEnd => K::BreakEnd,
    }
}

async fn produce_attendance(
    producer: &rdkafka::producer::FutureProducer,
    people: u64,
) -> Result<usize, Box<dyn Error>> {
    let mut total = 0;
    let mut pending = Vec::with_capacity(20_000);
    for p in 0..people {
        let person = Uuid::from_u64_pair(2, p).to_string();
        for year in [2024, 2025, 2026] {
            for e in synth::generate(synth::DEFAULT_SEED, p, year).attendance_events {
                let at = Some(prost_types::Timestamp {
                    seconds: e.at.as_second(),
                    nanos: 0,
                });
                let id = Uuid::from_u64_pair(4, total as u64).to_string();
                let flags = if e.uncertain {
                    vec![att::AttendanceFlag::UncertainTime as i32]
                } else {
                    Vec::new()
                };
                let payload = att::AttendanceEvent {
                    id: id.clone(),
                    person_id: person.clone(),
                    kind: kind(e.kind) as i32,
                    at,
                    received_at: at,
                    source: att::AttendanceSource::Kiosk as i32,
                    remote: e.remote,
                    flags,
                    version: 1,
                    ..Default::default()
                }
                .encode_to_vec();
                let record = FutureRecord::to(ATTENDANCE_EVENTS)
                    .key(id.as_bytes())
                    .payload(&payload);
                pending.push(producer.send_result(record).map_err(|(e, _)| e)?);
                total += 1;
                if pending.len() == 20_000 {
                    for delivery in pending.drain(..) {
                        delivery.await?.map_err(|(e, _)| e)?;
                    }
                }
            }
        }
    }
    for delivery in pending {
        delivery.await?.map_err(|(e, _)| e)?;
    }
    Ok(total)
}
