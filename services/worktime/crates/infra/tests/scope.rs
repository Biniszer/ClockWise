#![allow(clippy::unwrap_used, reason = "integration test")]

use std::collections::HashMap;

use infra::scope::{Department, Employment, Entry, Grant, Model, Scope};
use jiff::civil::Date;
use serde::Deserialize;
use uuid::Uuid;

#[derive(Deserialize)]
struct FixtureDepartment {
    id: Uuid,
    start: Date,
    parent: Vec<Entry<Option<Uuid>>>,
}

#[derive(Deserialize)]
struct FixtureEmployment {
    id: Uuid,
    person: Uuid,
    start: Date,
    end: Option<Date>,
    department: Vec<Entry<Uuid>>,
}

#[derive(Deserialize)]
struct FixtureGrant {
    employment: Uuid,
    role: String,
    scope: Scope,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Case {
    name: String,
    actor: Uuid,
    permission: String,
    target: Uuid,
    day: Option<Date>,
    period_end: Option<Date>,
    expected: bool,
}

#[derive(Deserialize)]
struct DepartmentCase {
    name: String,
    actor: Uuid,
    permission: String,
    day: Date,
    all: bool,
    departments: Vec<Uuid>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Fixture {
    today: Date,
    departments: Vec<FixtureDepartment>,
    employments: Vec<FixtureEmployment>,
    roles: HashMap<String, Vec<String>>,
    grants: Vec<FixtureGrant>,
    cases: Vec<Case>,
    department_cases: Vec<DepartmentCase>,
}

#[test]
fn shared_cases() {
    let f: Fixture =
        serde_json::from_str(include_str!("../../../../../contracts/scope/cases.json")).unwrap();
    let model = Model::new(
        f.departments
            .into_iter()
            .map(|d| Department {
                id: d.id,
                start: d.start,
                parent: d.parent,
            })
            .collect(),
        f.employments
            .into_iter()
            .map(|e| Employment {
                id: e.id,
                person: e.person,
                start: e.start,
                end: e.end,
                department: e.department,
            })
            .collect(),
        f.grants
            .into_iter()
            .map(|g| Grant {
                employment: g.employment,
                permissions: f.roles[&g.role].clone(),
                scope: g.scope,
            })
            .collect(),
        f.today,
    );
    let mut failures = Vec::new();
    for c in f.cases {
        let got = match (c.day, c.period_end) {
            (Some(day), _) => model.covers_day(c.actor, &c.permission, c.target, day),
            (None, Some(end)) => model.covers_period(c.actor, &c.permission, c.target, end),
            (None, None) => panic!("{}: no day or periodEnd", c.name),
        };
        if got != c.expected {
            failures.push(format!("{}: got {got}", c.name));
        }
    }
    for c in f.department_cases {
        let got = model.departments(c.actor, &c.permission, c.day);
        if got != (c.all, c.departments.clone()) {
            failures.push(format!("{}: got {got:?}", c.name));
        }
    }
    assert!(failures.is_empty(), "{failures:#?}");
}
