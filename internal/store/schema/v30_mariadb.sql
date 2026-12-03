alter table monitors add column if not exists http_method text not null default 'GET'
	check (http_method in ('GET', 'HEAD'));
