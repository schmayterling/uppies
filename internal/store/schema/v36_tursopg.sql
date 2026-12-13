alter table monitors rename column kind to previous_kind;

-- TursoPG cannot add a checked column. Monitor writes validate the kind in the store.
alter table monitors add column kind text collate "C" not null default 'http';

update monitors set kind = previous_kind;

alter table monitors drop column previous_kind;
