# A theme for AutoPanel's sites

The layouts here are AutoPanel's own, so a site with this theme looks like its Journal. Change them, and delete
those you don't want to change: a page without a layout of yours is AutoPanel's.

```text
layouts/Article.astro    a document's page
layouts/List.astro       a folder's page
layouts/Home.astro       the home page
layouts/Search.astro     the search page: keep its `<div id="search" …>`, which the search fills
components/              your own .astro, .ts and .json files
styles/                  your own .css files
assets/                  images and fonts, served at /_theme/<name>
```

They are [Astro](https://docs.astro.build) components. Each is given what its page is about: `doc`,
`folder`, or `named` (the document that the configuration makes the home page, if it does).

## What a layout can import

| | |
|---|---|
| `kit:input` | the site's documents, folders and configuration, and what reads them: `fragment(doc)` is a document's text as HTML, `children(path)` what a folder holds, `latest(20)` the newest documents, `links(doc)` what a document links to and what links to it, `href(path)` a page's address |
| `kit:Base` | AutoPanel's whole frame: head, menu, footer. `<Base look="docs" …>` gives it the look of Docs |
| `kit:Head` | a page's head alone, for a frame of your own; the search page's takes `search` |
| `../styles/mine.css`, `../components/Card.astro` | your own files |

`Home.astro` lists the newest documents. To list what the site's root holds, as Docs does, write
`const entries = children('');`.

## Adding it

In the panel: **Sites › Themes › Add**, then **Sites › Sites › Theme** for a site. Or:

```sh
sudo autopanel --call site.theme.put '{"name": "mine", "from": "/home/ana/mine"}'
sudo autopanel --call site.set '{"host": "blog.example.com", "theme": "mine"}'
```

Add it again after each change; the sites that use it are built again. If a build fails, the pages that
are served stay, and the site's details say why: the file and the line where Astro names them, or else
what was refused in a page, or that the build ran out of its 120 seconds or its 512 MB.

## What isn't allowed

- Scripts, forms, style attributes, and anything from another host: the build is refused.
- Links, other folders, more than 500 files, 5 MiB in all or 1 MiB a file: the folder is refused. One
  layout at least has to be there.
- Protected, internal and private documents keep AutoPanel's look.
