alter table users add column if not exists email varchar(320) not null default '';

alter table users add column if not exists role varchar(16) not null default 'admin';

create table if not exists password_resets (
	token_hash char(64) not null primary key,
	user_id bigint not null,
	expires_at_ms bigint not null,
	key password_resets_user (user_id),
	constraint password_reset_user foreign key (user_id) references users(id) on delete cascade
) engine=InnoDB default charset=utf8mb4 collate=utf8mb4_nopad_bin;
