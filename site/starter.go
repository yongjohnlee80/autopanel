// Package kit holds the parts of the site kit's source that AutoPanel gives an
// owner to start a theme from.
package kit

import "embed"

// Layouts are the kit's four layouts, at src/layouts: the ones of the image that
// a release builds from the same tree.
//
//go:embed src/layouts/Article.astro src/layouts/List.astro src/layouts/Home.astro src/layouts/Search.astro
var Layouts embed.FS
