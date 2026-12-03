-- TursoPG does not support adding a column with a CHECK constraint. The app only writes GET or HEAD.
alter table monitors add column http_method text not null default 'GET';
