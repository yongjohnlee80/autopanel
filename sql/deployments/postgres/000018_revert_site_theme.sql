-- 000018, undone. A site of a theme of the owner's gets the kit's journal: an
-- earlier core refuses a configuration that names another.
UPDATE site SET config = jsonb_set(config::jsonb, '{theme}', '"journal"')::text WHERE id IN (SELECT site_id FROM site_theme_use);
DROP TABLE site_theme_use;
DROP TABLE site_theme_file;
DROP TABLE site_theme;
