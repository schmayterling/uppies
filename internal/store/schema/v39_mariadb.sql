alter table monitors modify column kind text not null check (kind in ('http', 'tcp', 'dns', 'ping', 'push', 'quic', 'smtp', 'postgres', 'group', 'container'));
