alter table monitors add column dane integer not null default 0 check (dane in (0, 1));
