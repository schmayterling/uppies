alter table monitors add column if not exists http_headers text not null default '';
