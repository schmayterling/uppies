alter table sessions add column if not exists created_at_ms bigint not null default 0;

alter table sessions add column if not exists last_seen_at_ms bigint not null default 0;

update sessions set created_at_ms = greatest(0, expires_at_ms - 2592000000) where created_at_ms = 0;

alter table api_tokens add column if not exists last_used_at_ms bigint default null;

alter table monitors add column if not exists push_token_hash text collate "C" not null default '';

create unique index if not exists monitors_push_token_hash on monitors(push_token_hash) where push_token_hash <> '';

alter table users add column if not exists totp_pending_secret_enc text collate "C" not null default '';

alter table users add column if not exists totp_pending_expires_at_ms bigint not null default 0;

alter table users add column if not exists totp_secret_enc text collate "C" not null default '';

alter table users add column if not exists totp_enrolled_at_ms bigint not null default 0;

alter table users add column if not exists totp_last_used_step bigint not null default 0;

create table if not exists mfa_pending_logins (
	token_hash text collate "C" primary key check (length(token_hash) = 64),
	user_id bigint not null references users(id) on delete cascade,
	expires_at_ms bigint not null,
	attempts integer not null default 0 check (attempts >= 0)
);

create index if not exists mfa_pending_logins_expires on mfa_pending_logins(expires_at_ms);

create table if not exists mfa_recovery_codes (
	code_hash text collate "C" primary key check (length(code_hash) = 64),
	user_id bigint not null references users(id) on delete cascade,
	created_at_ms bigint not null,
	used_at_ms bigint
);

create index if not exists mfa_recovery_codes_user on mfa_recovery_codes(user_id);
