drop index if exists monitors_push_token;

alter table monitors drop column if exists push_token;
