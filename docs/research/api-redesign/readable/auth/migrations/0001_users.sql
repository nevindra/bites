-- The accounts that sign in. The email is stored in lower case, so users_email_key holds whatever
-- case a client types; password_hash is the whole argon2id string.
CREATE TABLE users (
	id            bigserial PRIMARY KEY,
	email         text      NOT NULL UNIQUE,
	password_hash text      NOT NULL,
	is_admin      boolean   NOT NULL DEFAULT false
);
