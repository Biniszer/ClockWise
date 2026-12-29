package migrations

const (
	APIRole    = "organization_api"
	AccessRole = "organization_access"
)

const grants = `
REVOKE ALL ON ALL TABLES IN SCHEMA public, access FROM organization_api, organization_access;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public, access FROM organization_api, organization_access;
REVOKE ALL ON SCHEMA public, access FROM organization_api, organization_access;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;

DO $$ BEGIN EXECUTE format('GRANT CONNECT ON DATABASE %I TO organization_api, organization_access', current_database()); END $$;
GRANT USAGE ON SCHEMA public TO organization_api, organization_access;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO organization_api, organization_access;
REVOKE SELECT ON pairing_codes, access_requests, access_confirmations, access_mails FROM organization_api;

GRANT INSERT, UPDATE, DELETE ON persons, employments, departments, holidays, badges, badge_keys, outbox TO organization_api;
GRANT INSERT ON person_deletions TO organization_api;
GRANT USAGE ON SEQUENCE outbox_id_seq TO organization_api, organization_access;

GRANT INSERT, UPDATE, DELETE ON accounts, identities, idp_jobs, roles, role_assignments, assignment_audit, devices, pairing_codes, access_requests, access_confirmations, access_mails
    TO organization_access;
GRANT INSERT ON persons, employments, outbox TO organization_access;
GRANT USAGE ON SCHEMA access TO organization_access;
GRANT SELECT, INSERT, UPDATE, DELETE ON access.outbox TO organization_access;
GRANT USAGE ON SEQUENCE access.outbox_id_seq TO organization_access;
`
