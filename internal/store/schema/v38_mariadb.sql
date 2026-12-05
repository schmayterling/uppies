alter table monitors modify column kind text not null check (kind in ('http', 'tcp', 'dns', 'ping', 'push', 'quic', 'smtp', 'postgres', 'group'));

alter table monitors add column if not exists group_rule text not null default 'any' check (group_rule in ('any', 'all'));

create table if not exists monitor_group_members (
	group_id bigint not null,
	member_id bigint not null,
	primary key (group_id, member_id),
	key monitor_group_members_member (member_id),
	foreign key (group_id) references monitors(id) on delete cascade,
	foreign key (member_id) references monitors(id) on delete cascade
) engine=InnoDB default charset=utf8mb4 collate=utf8mb4_nopad_bin;
