-- TursoPG does not support adding a column with a CHECK constraint. The app only writes 0 or 1.
alter table monitors add column ignore_tls_errors smallint not null default 0;
