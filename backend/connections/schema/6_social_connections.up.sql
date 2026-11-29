CREATE TABLE social_intents (
 state text PRIMARY KEY,
 kind text NOT NULL CHECK (kind IN ('facebook', 'instagram')),
 owner_id text NOT NULL,
 session_id text NOT NULL,
 browser_binding text NOT NULL,
 expires_at timestamptz NOT NULL DEFAULT now() + interval '10 minutes',
 UNIQUE (owner_id, session_id, kind)
);

ALTER TABLE connections
 DROP CONSTRAINT connection_kind,
 ADD COLUMN social_subject text,
 ADD COLUMN social_label text,
 ADD UNIQUE (owner_id, kind, social_subject),
 ADD CONSTRAINT connection_kind CHECK (
  (kind = 'gmail' AND google_subject IS NOT NULL AND email IS NOT NULL
   AND github_subject IS NULL AND github_login IS NULL
   AND ssh_host IS NULL AND ssh_port IS NULL AND ssh_user IS NULL AND ssh_fingerprint IS NULL
   AND social_subject IS NULL AND social_label IS NULL)
  OR
  (kind = 'ssh' AND google_subject IS NULL AND email IS NULL
   AND github_subject IS NULL AND github_login IS NULL
   AND ssh_host IS NOT NULL AND ssh_port IS NOT NULL AND ssh_port BETWEEN 1 AND 65535
   AND ssh_user IS NOT NULL AND ssh_fingerprint IS NOT NULL
   AND social_subject IS NULL AND social_label IS NULL)
  OR
  (kind = 'github' AND github_subject IS NOT NULL AND github_login IS NOT NULL
   AND google_subject IS NULL AND email IS NULL
   AND ssh_host IS NULL AND ssh_port IS NULL AND ssh_user IS NULL AND ssh_fingerprint IS NULL
   AND social_subject IS NULL AND social_label IS NULL)
  OR
  (kind IN ('facebook', 'instagram') AND social_subject IS NOT NULL AND social_label IS NOT NULL
   AND google_subject IS NULL AND email IS NULL
   AND github_subject IS NULL AND github_login IS NULL
   AND ssh_host IS NULL AND ssh_port IS NULL AND ssh_user IS NULL AND ssh_fingerprint IS NULL)
 );
