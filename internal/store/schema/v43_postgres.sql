alter table maintenance_windows add column if not exists canceled_at_ms bigint default null;
