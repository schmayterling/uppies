create table if not exists login_attempts (
	key_hash text collate "C" primary key check (length(key_hash) = 64),
	failures integer not null default 0 check (failures >= 0),
	window_start_ms bigint not null,
	updated_at_ms bigint not null
);

create index if not exists login_attempts_updated on login_attempts(updated_at_ms);

alter table sessions add column if not exists ip_address text collate "C" not null default '';

alter table sessions add column if not exists user_agent text collate "C" not null default '';

alter table users add column if not exists pending_email text collate "C" not null default '' check (length(pending_email) <= 320);

alter table users add column if not exists pending_email_token_hash text collate "C" not null default '';

alter table users add column if not exists pending_email_expires_at_ms bigint not null default 0;

alter table oidc_transactions add column if not exists action text collate "C" not null default 'link';

alter table oidc_transactions add column if not exists target_issuer text collate "C" not null default '';

alter table oidc_transactions add column if not exists target_subject text collate "C" not null default '';

create table if not exists auth_stepups (
	token_hash text collate "C" primary key check (length(token_hash) = 64),
	user_id bigint not null references users(id) on delete cascade,
	expires_at_ms bigint not null
);

create index if not exists auth_stepups_expires on auth_stepups(expires_at_ms);
