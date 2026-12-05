alter table monitors add column if not exists dane smallint not null default 0 check (dane in (0, 1));
