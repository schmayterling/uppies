alter table monitors rename column kind to previous_kind;

alter table monitors add column kind text not null default 'http' check (kind in ('http', 'tcp', 'dns', 'ping', 'push', 'quic', 'smtp', 'postgres', 'group', 'container'));

update monitors set kind = previous_kind;

alter table monitors drop column previous_kind;
