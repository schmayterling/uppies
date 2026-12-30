alter table users add column if not exists theme text collate "C" not null default 'auto' check (theme in ('auto', 'light', 'dark'));
alter table users add column if not exists accent_hue integer not null default 200 check (accent_hue between 0 and 360);

update users set
	theme = case (select value from instance_settings where key = 'theme')
		when 'light' then 'light'
		when 'dark' then 'dark'
		else 'auto'
	end,
	accent_hue = cast(coalesce(
		(select value from instance_settings where key = 'accent_hue'),
		'200'
	) as integer);
