alter table monitors add column if not exists unique_push_token_hash varchar(64) as (nullif(push_token_hash, '')) virtual invisible;

create unique index if not exists monitors_push_token_hash on monitors (unique_push_token_hash);

create index if not exists monitors_push_token_hash_lookup on monitors (push_token_hash);

alter table monitors drop index if exists monitors_push_token;

alter table monitors drop index if exists monitors_push_token_lookup;

alter table monitors drop column if exists unique_push_token;

alter table monitors drop column if exists push_token;
