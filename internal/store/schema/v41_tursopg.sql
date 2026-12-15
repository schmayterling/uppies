alter table users add column if not exists email text collate "C" not null default '' check (length(email) <= 320);

alter table users add column if not exists role text collate "C" not null default 'admin' check (role in ('admin', 'editor', 'viewer'));

create table if not exists password_resets (
	token_hash text collate "C" primary key check (length(token_hash) = 64),
	user_id bigint not null references users(id) on delete cascade,
	expires_at_ms bigint not null
);

create index if not exists password_resets_user on password_resets(user_id);
