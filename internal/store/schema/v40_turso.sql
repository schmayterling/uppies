alter table users add column email text not null default '' check (length(email) <= 320);

alter table users add column role text not null default 'admin' check (role in ('admin', 'editor', 'viewer'));

create table if not exists password_resets (
	token_hash text not null primary key check (length(token_hash) = 64),
	user_id integer not null references users(id) on delete cascade,
	expires_at_ms integer not null
) strict;

create index if not exists password_resets_user on password_resets(user_id);
