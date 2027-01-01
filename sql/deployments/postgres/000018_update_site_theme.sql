-- 000018: a site's look by a theme of the owner's.
--
-- site_theme: a theme of this host's, kept whole and replaced whole.
--   sha256  over its files' paths and contents, in order
--
-- site_theme_file: one of its files, by its path in the theme.
--
-- site_theme_use: the theme a site's configuration names, when it is one of
-- these and not the kit's. A theme in use cannot be removed; the row goes
-- with its site.
CREATE TABLE site_theme (
  name   text COLLATE "C" PRIMARY KEY,
  sha256 text COLLATE "C" NOT NULL,
  at     bigint NOT NULL,
  CHECK (name <> '' AND sha256 <> '')
);

CREATE TABLE site_theme_file (
  theme text COLLATE "C" NOT NULL REFERENCES site_theme(name) ON DELETE CASCADE,
  path  text COLLATE "C" NOT NULL,
  data  bytea NOT NULL,
  PRIMARY KEY (theme, path)
);

CREATE TABLE site_theme_use (
  site_id bigint PRIMARY KEY REFERENCES site(id) ON DELETE CASCADE,
  theme   text COLLATE "C" NOT NULL REFERENCES site_theme(name)
);
CREATE INDEX site_theme_use_theme ON site_theme_use(theme);
