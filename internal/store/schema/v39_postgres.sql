alter table monitors drop constraint monitors_kind_check,
	add constraint monitors_kind_check check (kind in ('http', 'tcp', 'dns', 'ping', 'push', 'quic', 'smtp', 'postgres', 'group', 'container'));
