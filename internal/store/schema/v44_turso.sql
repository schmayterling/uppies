alter table sessions add column created_at_ms integer not null default 0;

alter table sessions add column last_seen_at_ms integer not null default 0;

update sessions set created_at_ms = max(0, expires_at_ms - 2592000000) where created_at_ms = 0;

alter table api_tokens add column last_used_at_ms integer;

alter table monitors add column push_token_hash text not null default '';

create unique index if not exists monitors_push_token_hash on monitors(push_token_hash) where push_token_hash <> '';

alter table users add column totp_pending_secret_enc text not null default '';

alter table users add column totp_pending_expires_at_ms integer not null default 0;

alter table users add column totp_secret_enc text not null default '';

alter table users add column totp_enrolled_at_ms integer not null default 0;

alter table users add column totp_last_used_step integer not null default 0;

create table if not exists mfa_pending_logins (
	token_hash text not null primary key check (length(token_hash) = 64),
	user_id integer not null references users(id) on delete cascade,
	expires_at_ms integer not null,
	attempts integer not null default 0 check (attempts >= 0)
) strict;

create index if not exists mfa_pending_logins_expires on mfa_pending_logins(expires_at_ms);

create table if not exists mfa_recovery_codes (
	code_hash text not null primary key check (length(code_hash) = 64),
	user_id integer not null references users(id) on delete cascade,
	created_at_ms integer not null,
	used_at_ms integer
) strict;

create index if not exists mfa_recovery_codes_user on mfa_recovery_codes(user_id);
