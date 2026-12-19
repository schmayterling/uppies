create table if not exists login_attempts (
	key_hash char(64) not null primary key,
	failures integer not null default 0,
	window_start_ms bigint not null,
	updated_at_ms bigint not null,
	key login_attempts_updated (updated_at_ms)
) engine=InnoDB default charset=utf8mb4 collate=utf8mb4_nopad_bin;

alter table sessions add column if not exists ip_address varchar(64) not null default '';

alter table sessions add column if not exists user_agent varchar(512) not null default '';

alter table users add column if not exists pending_email varchar(320) not null default '';

alter table users add column if not exists pending_email_token_hash char(64) not null default '';

alter table users add column if not exists pending_email_expires_at_ms bigint not null default 0;

alter table oidc_transactions add column if not exists action varchar(16) not null default 'link';

alter table oidc_transactions add column if not exists target_issuer varchar(2048) not null default '';

alter table oidc_transactions add column if not exists target_subject varchar(255) not null default '';

create table if not exists auth_stepups (
	token_hash char(64) not null primary key,
	user_id bigint not null,
	expires_at_ms bigint not null,
	key auth_stepups_expires (expires_at_ms),
	constraint auth_stepup_user foreign key (user_id) references users(id) on delete cascade
) engine=InnoDB default charset=utf8mb4 collate=utf8mb4_nopad_bin;
