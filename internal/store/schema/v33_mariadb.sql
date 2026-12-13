alter table alert_channels add column if not exists webhook_body text not null default '';
