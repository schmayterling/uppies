alter table monitors add column if not exists ignore_tls_errors smallint not null default 0
	check (ignore_tls_errors in (0, 1));
