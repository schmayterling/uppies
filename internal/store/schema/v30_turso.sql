alter table monitors add column http_method text not null default 'GET' check (http_method in ('GET', 'HEAD'));
