use std::collections::{BTreeSet, HashMap, HashSet};

use jiff::civil::Date;
use serde::{Deserialize, Serialize};
use uuid::Uuid;

#[derive(Debug, Clone, Deserialize)]
pub struct Entry<T> {
    pub from: Date,
    pub value: T,
}

fn at<T>(axis: &[Entry<T>], day: Date) -> Option<&T> {
    axis.iter().rev().find(|e| e.from <= day).map(|e| &e.value)
}

#[derive(Debug, Clone)]
pub struct Department {
    pub id: Uuid,
    pub start: Date,
    pub parent: Vec<Entry<Option<Uuid>>>,
}

#[derive(Debug, Clone)]
pub struct Employment {
    pub id: Uuid,
    pub person: Uuid,
    pub start: Date,
    pub end: Option<Date>,
    pub department: Vec<Entry<Uuid>>,
}

impl Employment {
    fn active_on(&self, day: Date) -> bool {
        self.start <= day && self.end.is_none_or(|end| day <= end)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DepartmentScope {
    #[serde(rename = "departmentId")]
    pub department: Uuid,
    pub include_subtree: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "camelCase")]
pub enum Scope {
    #[serde(rename = "self")]
    Own,
    Organization,
    Departments {
        departments: Vec<DepartmentScope>,
    },
}

#[derive(Debug, Clone)]
pub struct Grant {
    pub employment: Uuid,
    pub permissions: Vec<String>,
    pub scope: Scope,
}

pub struct Model {
    departments: HashMap<Uuid, Department>,
    employments: HashMap<Uuid, Employment>,
    grants: Vec<Grant>,
    today: Date,
}

impl Model {
    pub fn new(
        departments: Vec<Department>,
        employments: Vec<Employment>,
        grants: Vec<Grant>,
        today: Date,
    ) -> Self {
        Self {
            departments: departments.into_iter().map(|d| (d.id, d)).collect(),
            employments: employments.into_iter().map(|e| (e.id, e)).collect(),
            grants,
            today,
        }
    }

    fn active<'a>(&'a self, actor: Uuid, permission: &'a str) -> impl Iterator<Item = &'a Grant> {
        self.grants.iter().filter(move |g| {
            self.employments.get(&g.employment).is_some_and(|holder| {
                holder.person == actor
                    && holder.active_on(self.today)
                    && g.permissions.iter().any(|p| p == permission)
            })
        })
    }

    fn within(&self, department: Uuid, root: Uuid, subtree: bool, day: Date) -> bool {
        if department == root {
            return true;
        }
        if !subtree {
            return false;
        }
        let mut seen = HashSet::new();
        let mut current = department;
        while seen.insert(current) {
            let Some(parent) = self
                .departments
                .get(&current)
                .and_then(|d| at(&d.parent, day))
                .copied()
                .flatten()
            else {
                return false;
            };
            if parent == root {
                return true;
            }
            current = parent;
        }
        false
    }

    pub fn covers_day(&self, actor: Uuid, permission: &str, target: Uuid, day: Date) -> bool {
        let Some(t) = self.employments.get(&target).filter(|t| t.active_on(day)) else {
            return false;
        };
        let department = at(&t.department, day).copied();
        self.active(actor, permission).any(|g| match &g.scope {
            Scope::Own => t.person == actor,
            Scope::Organization => true,
            Scope::Departments { departments } => departments.iter().any(|d| {
                department.is_some_and(|dep| self.within(dep, d.department, d.include_subtree, day))
            }),
        })
    }

    pub fn covers_period(
        &self,
        actor: Uuid,
        permission: &str,
        target: Uuid,
        period_end: Date,
    ) -> bool {
        self.covers_day(actor, permission, target, period_end.min(self.today))
    }

    pub fn departments(&self, actor: Uuid, permission: &str, day: Date) -> (bool, Vec<Uuid>) {
        let mut ids = BTreeSet::new();
        for g in self.active(actor, permission) {
            match &g.scope {
                Scope::Organization => return (true, Vec::new()),
                Scope::Own => {}
                Scope::Departments { departments } => {
                    for d in departments {
                        ids.extend(
                            self.departments.keys().filter(|id| {
                                self.within(**id, d.department, d.include_subtree, day)
                            }),
                        );
                    }
                }
            }
        }
        (false, ids.into_iter().collect())
    }
}
