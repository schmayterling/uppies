alter table sessions add column if not exists created_at_ms bigint not null default 0;

alter table sessions add column if not exists last_seen_at_ms bigint not null default 0;

update sessions set created_at_ms = greatest(0, expires_at_ms - 2592000000) where created_at_ms = 0;

alter table api_tokens add column if not exists last_used_at_ms bigint default null;

alter table monitors add column if not exists push_token_hash varchar(64) not null default '';

alter table users add column if not exists totp_pending_secret_enc varchar(512) not null default '';

alter table users add column if not exists totp_pending_expires_at_ms bigint not null default 0;

alter table users add column if not exists totp_secret_enc varchar(512) not null default '';

alter table users add column if not exists totp_enrolled_at_ms bigint not null default 0;

alter table users add column if not exists totp_last_used_step bigint not null default 0;

create table if not exists mfa_pending_logins (
	token_hash char(64) not null primary key,
	user_id bigint not null,
	expires_at_ms bigint not null,
	attempts integer not null default 0,
	key mfa_pending_logins_expires (expires_at_ms),
	constraint mfa_pending_login_user foreign key (user_id) references users(id) on delete cascade
) engine=InnoDB default charset=utf8mb4 collate=utf8mb4_nopad_bin;

create table if not exists mfa_recovery_codes (
	code_hash char(64) not null primary key,
	user_id bigint not null,
	created_at_ms bigint not null,
	used_at_ms bigint,
	key mfa_recovery_codes_user (user_id),
	constraint mfa_recovery_code_user foreign key (user_id) references users(id) on delete cascade
) engine=InnoDB default charset=utf8mb4 collate=utf8mb4_nopad_bin;
