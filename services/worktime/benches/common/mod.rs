pub mod machine;

use std::error::Error;
use std::time::{SystemTime, UNIX_EPOCH};

use adapters::copies::{self, Identities, Role, RoleAssignment, Versioned};
use aws_lc_rs::rand::SystemRandom;
use aws_lc_rs::rsa::{KeyPair, KeySize, PublicKeyComponents};
use aws_lc_rs::signature::{KeyPair as _, RSA_PKCS1_SHA256};
use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use engine::PersonId;
use serde_json::json;
use sqlx::PgPool;
use uuid::Uuid;

pub const ISSUER: &str = "http://bench.idp";
pub const AUDIENCE: &str = "clockwise-bench";
const SUBJECT: &str = "bench";
const KID: &str = "bench";
const ROLE: Uuid = Uuid::from_u128(0xBE7C_0001);
const ASSIGNMENT: Uuid = Uuid::from_u128(0xBE7C_0002);

pub struct Idp {
    pair: KeyPair,
    pub jwks_url: String,
}

impl Idp {
    pub async fn start() -> Result<Self, Box<dyn Error>> {
        let pair = KeyPair::generate(KeySize::Rsa2048)?;
        let public: PublicKeyComponents<Vec<u8>> = pair.public_key().into();
        let jwks = json!({ "keys": [{
            "kty": "RSA", "kid": KID, "alg": "RS256", "use": "sig",
            "n": URL_SAFE_NO_PAD.encode(public.n), "e": URL_SAFE_NO_PAD.encode(public.e),
        }] });
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await?;
        let jwks_url = format!("http://{}/keys", listener.local_addr()?);
        let router = axum::Router::new().route(
            "/keys",
            axum::routing::get(move || std::future::ready(axum::Json(jwks.clone()))),
        );
        tokio::spawn(axum::serve(listener, router).into_future());
        Ok(Self { pair, jwks_url })
    }

    pub fn token(&self) -> Result<String, Box<dyn Error>> {
        let now = SystemTime::now().duration_since(UNIX_EPOCH)?.as_secs();
        let header = json!({ "alg": "RS256", "typ": "JWT", "kid": KID });
        let claims = json!({ "iss": ISSUER, "aud": AUDIENCE, "sub": SUBJECT, "iat": now, "exp": now + 86_400 });
        let input = format!(
            "{}.{}",
            URL_SAFE_NO_PAD.encode(header.to_string()),
            URL_SAFE_NO_PAD.encode(claims.to_string())
        );
        let mut signature = vec![0; self.pair.public_modulus_len()];
        self.pair.sign(
            &RSA_PKCS1_SHA256,
            &SystemRandom::new(),
            input.as_bytes(),
            &mut signature,
        )?;
        Ok(format!("{input}.{}", URL_SAFE_NO_PAD.encode(signature)))
    }
}

pub async fn grant_measures_read(pool: &PgPool) -> Result<(), Box<dyn Error>> {
    let (employment, person): (Uuid, Uuid) = sqlx::query_as(
        "SELECT id, person_id FROM employments_copy
         WHERE data->'department'->-1->'until' = 'null'::jsonb ORDER BY id LIMIT 1",
    )
    .fetch_one(pool)
    .await?;
    let mut conn = pool.acquire().await?;
    copies::upsert_identities(
        &mut conn,
        &[Versioned {
            version: 1,
            value: Identities {
                person: PersonId(person),
                subjects: vec![SUBJECT.to_owned()],
                blocked: false,
            },
        }],
    )
    .await?;
    copies::upsert_roles(
        &mut conn,
        &[Versioned {
            version: 1,
            value: Role {
                id: ROLE,
                permissions: vec!["measures.read".to_owned()],
            },
        }],
    )
    .await?;
    copies::upsert_role_assignments(
        &mut conn,
        &[Versioned {
            version: 1,
            value: RoleAssignment {
                id: ASSIGNMENT,
                employment,
                person: Some(person),
                role: ROLE,
                scope: infra::scope::Scope::Organization,
            },
        }],
    )
    .await?;
    Ok(())
}
