alter table monitors rename column kind to previous_kind;

alter table monitors add column kind text not null default 'http' check (kind in ('http', 'tcp', 'dns', 'ping', 'push', 'quic', 'smtp', 'postgres', 'group'));

update monitors set kind = previous_kind;

alter table monitors drop column previous_kind;

alter table monitors add column group_rule text not null default 'any' check (group_rule in ('any', 'all'));

create table if not exists monitor_group_members (
	group_id integer not null references monitors(id) on delete cascade,
	member_id integer not null references monitors(id) on delete cascade,
	primary key (group_id, member_id)
) strict;

create index if not exists monitor_group_members_member on monitor_group_members(member_id);
