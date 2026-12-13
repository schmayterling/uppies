alter table monitors drop constraint monitors_kind_check,
	add constraint monitors_kind_check check (kind in ('http', 'tcp', 'dns', 'ping', 'push', 'quic', 'smtp', 'postgres', 'group'));

alter table monitors add column group_rule text collate "C" not null default 'any' check (group_rule in ('any', 'all'));

create table if not exists monitor_group_members (
	group_id bigint not null references monitors(id) on delete cascade,
	member_id bigint not null references monitors(id) on delete cascade,
	primary key (group_id, member_id)
);

create index if not exists monitor_group_members_member on monitor_group_members(member_id);
