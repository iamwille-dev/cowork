CREATE TABLE IF NOT EXISTS cowork_social_migrations (
 owner_id text NOT NULL,
 kind text NOT NULL CHECK (kind IN ('instagram','facebook')),
 social_subject text NOT NULL,
 legacy_connection_id text NOT NULL,
 cowork_account_id text NOT NULL,
 migrated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (owner_id,kind,social_subject)
);
