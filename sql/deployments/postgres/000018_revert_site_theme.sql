-- 000018, undone. A site of a theme of the owner's gets the kit's journal: an
-- earlier core refuses a configuration that names another. It is owed a build, or
-- its pages would stay the theme's until something else asks for one.
UPDATE site SET config = jsonb_set(config::jsonb, '{theme}', '"journal"')::text,
	build = build + 1, build_state = 'waiting' WHERE id IN (SELECT site_id FROM site_theme_use);
DROP TABLE site_theme_use;
DROP TABLE site_theme_file;
DROP TABLE site_theme;
