create table if not exists login_attempts (
	key_hash text not null primary key check (length(key_hash) = 64),
	failures integer not null default 0 check (failures >= 0),
	window_start_ms integer not null,
	updated_at_ms integer not null
) strict;

create index if not exists login_attempts_updated on login_attempts(updated_at_ms);

alter table sessions add column ip_address text not null default '';

alter table sessions add column user_agent text not null default '';

alter table users add column pending_email text not null default '' check (length(pending_email) <= 320);

alter table users add column pending_email_token_hash text not null default '';

alter table users add column pending_email_expires_at_ms integer not null default 0;

alter table oidc_transactions add column action text not null default 'link';

alter table oidc_transactions add column target_issuer text not null default '';

alter table oidc_transactions add column target_subject text not null default '';

create table if not exists auth_stepups (
	token_hash text not null primary key check (length(token_hash) = 64),
	user_id integer not null references users(id) on delete cascade,
	expires_at_ms integer not null
) strict;

create index if not exists auth_stepups_expires on auth_stepups(expires_at_ms);
