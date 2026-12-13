alter table monitors rename column kind to previous_kind;

-- TursoPG cannot add a checked column. Monitor writes validate the kind and group rule in the store.
alter table monitors add column kind text collate "C" not null default 'http';

update monitors set kind = previous_kind;

alter table monitors drop column previous_kind;

alter table monitors add column group_rule text collate "C" not null default 'any';

create table if not exists monitor_group_members (
	group_id bigint not null references monitors(id) on delete cascade,
	member_id bigint not null references monitors(id) on delete cascade,
	primary key (group_id, member_id)
);

create index if not exists monitor_group_members_member on monitor_group_members(member_id);
