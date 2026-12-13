alter table monitors add column http_method text collate "C" not null default 'GET' check (http_method in ('GET', 'HEAD'));
