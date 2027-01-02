# The site

AutoPanel's own site: a home page, a blog and documentation, published from AutoDoc. This page
grows with the feature. So far the rules and the storage exist; nothing is built or served yet.

## A document has one of four levels, and is private unless said

**Decided:** every published document is `public`, `protected`, `internal` or `private`.

| Level | Who may read |
| --- | --- |
| `public` | anyone |
| `protected` | anyone who was given its passphrase |
| `internal` | every member who is signed in |
| `private` | its owner, and the members it is shared with |

- **A first publish that names no level is private.** Publishing by mistake shows a document to
  its author, not to the world.
- **An update that names no level keeps the one it has.** Silence never changes who may read.
- An unknown level is refused, never guessed.
- Only a private document has a share list, of members, never including its owner.
- **Where each level is read:**

  | Level | Read at | With |
  | --- | --- | --- |
  | `public` | the site's own host | nothing |
  | `internal`, `private` | `https://<app host>/s/<site host>/<address>/` | a member's session |
  | `protected` | the site's own host | its passphrase, given once at the address |

**In the code:** `core/site/doc.go` (`Level`, `Doc.Check`).

## The core owns a document's identity

**Decided:** a document's ID, its owner and its level are the core's records. Nothing a build
writes, and nothing in a published file, is believed about them.

- **The ID is never used again.** A slug may be reused after a removal; the new document has a new
  ID, and nothing that named the old one (a grant, a path) opens the new.
- **The owner is the user who first published it, and never changes.** A user who owns documents
  cannot be removed until the documents are, and the refusal says so (`auth.has_documents`). There
  is no transfer: a way to give a document another owner would be a way to read it.
- **An update cannot move, rename or reassign a document:** it runs in one transaction with the
  read it was decided from, and the store keeps the ID, the site, the folder, the slug and the
  owner whatever the update says. Moving is its own verb (below).
- **Two counters:** the version rises when the content changes; the generation when who may read
  changes (the level, the share list).
- **A site's security generation** rises when something is taken from public, by a lower level, a
  removal or a move out of the public, and at nothing else. Pages built before the change carry the older number and are
  never served again.

**In the code:** `core/site/store.go`, `store/sites.go`, `sql/deployments/*/000010_update_sites.sql`.

## A site is a tree of folders and documents

**Decided:** everything on a site is a node, either a folder or a document. Folders nest, and
each site has one root folder.

- **A node's address is its path:** the slugs of its folders and its own, such as
  `/guides/install/linux/`. A slug is unique among its siblings, folders and documents together.
  Folders nest at most 8 deep, a folder holds at most 1,000 nodes, and an address is at most
  255 bytes.
- **A folder has a level, like a document, and a node is no more open than the most closed folder
  above it.** To read a node you must be allowed it and every folder above it. A public document
  in an internal folder is internal. A passphrase for a protected folder opens what it holds that
  is public; a protected node inside it needs its own passphrase too.
- **Lists are filtered node by node.** A folder you may not read is, to you, no folder at all.
- **Who puts things where:** anyone who may publish can put things at the root. Inside a folder,
  only its owner and an administrator can.
  - `parents: true` makes the missing folders of a path, private and yours, and only where you
    may put things.
- **A folder is removed only when empty.** The root is never changed, moved or removed.
- **A move is checked whole.** A folder can't move into itself or under itself, and everything it
  carries must stay within the depth and address limits. Moving anything public out of the public
  takes the public pages down first, as lowering a level does.
- **The public build** gets the nodes that are public along their whole path. A folder's page lists
  its public children.

**In the code:** `core/site/tree.go` (the verbs `site.folder.*`, `site.node.list`,
`site.node.move`), `MayAt` and `MayPutIn` in `core/site/access.go`, `Move` in `store/sites.go`.

## One table of who may do what

**Decided:** reading, listing, changing, protecting and removing a document are decided in one
place (`May`), from the level and from who asks: nobody, a passphrase's grant, a member, the
owner, an administrator.

- **An administrator reads everything on the site,** at every level, page and source: they answer
  for what the site holds, legally too. Each read that only the role allows is written to the
  audit log before anything is shown, naming the document and never its text; if the entry
  cannot be written, nothing is shown. An administrator can remove any document, and changes none
  that is not theirs.
- A grant opens a protected document and nothing else: not one that has since become internal or
  private.
- A document whose level is not one of the four is nobody's to read.
- A protected document is unlisted: only its owner, and an administrator, see it in a list.

**In the code:** `core/site/access.go`; `core/site/access_test.go` writes the whole table out.

## A document's level is changed without publishing it again

**Decided:** `site.doc.set` changes a document's level, its share list or its order, and keeps
what was published: the text, its files and its version. It is the owner's alone, as a publish is.

- **It follows a publish's rules.** A share list belongs to a private document. A level that puts a
  protected node above or below an internal or private one is refused. A document that runs its
  scripts stays public. A document that leaves protected loses its grants and keeps its passphrase.
- **A public document that stops being public has its page taken down before the call answers,** as
  when it is published so.
- **A call that changes nothing asks for no build, and writes nothing.** Naming what the document
  already has (its level, its order, its share list in any order) leaves its row as it was and
  records no update. The store decides this inside its transaction, for any update that brings no
  content; the same content published again is still recorded as a publish.
- **What a call did is told from the node as the change found it, never from the read before it.**
  A call reads the node, checks it, and then changes it; its owner may have published it again in
  between. This holds for every verb that changes a node: a publish, `site.doc.set`,
  `site.folder.set`, a move and both removals.
  - **A withdrawal is the store's word.** The store says, from inside its transaction, that the
    change lowered or removed a node that was public along its whole path. The pages are then
    taken down before the call answers. Nothing read earlier can overrule it, so a node made
    public in between is taken down too.
  - **Grants end in the change that takes a node out of protected.** The store deletes them in the
    same transaction as the new level, and keeps the passphrase. There is no second step that
    could fail after the level was written and leave a grant to open the node when it is
    protected again.

**In the panel,** Level and Share send their answer to the site the question was asked of, which
is kept with the node when the question is asked. The site on screen when the answer is sent may
be another.

**Why a verb of its own:** a level could otherwise be changed only by sending the whole document
again. The panel cannot do that for its owner without reading the source and sending it back, and
a publish from elsewhere in between would be lost under the older text.

**In the code:** `core/site/module.go` (`docSet`, `put`, `removeDoc`), `core/site/tree.go`
(`folderSet`, `folderRemove`), `core/site/doc.go` (`SameAs`), `store/sites.go` (`Update`,
`Remove`), `internal/ui/sites.go` (`setNode`); `TestADocumentsLevelIsSetWithoutPublishingAgain`,
`TestSettingALevelBuildsAsAPublishDoes`, `TestADocumentThatLeavesProtectedLosesItsGrants`,
`TestALevelIsSetOnTheDocumentAsItIsThen`, `TestWhatAChangeWithdrewIsTheStoresWord`,
`TestLeavingProtectedEndsTheGrantsWithTheChange`,
`TestANodeThatLeavesProtectedLosesItsGrantsInTheSameChange`,
`TestACallThatChangesNothingWritesNothing`, `TestAnUpdateThatChangesNothingWritesNothing`,
`TestALevelGoesToTheSiteItWasAskedOf`.

## What a document's files may be

**Decided:** a document's resources (an image it shows, a diagram, a chart, a table) belong to
that one document and are found only by their exact name under it.

- **A name is a relative path, taken byte for byte:** no absolute path, no `.` or `..` part, no
  backslash, no control character, at most six parts and 200 bytes. It is never cleaned into
  another name, so the name that was checked is the name that is served.
- **Names the site makes itself are refused:** a first part that starts with an underscore, and
  `index.html`.
- **Two names that differ only by case cannot both exist,** so a file system that folds case
  cannot serve one as the other.
- **A file is what its name and its first bytes both say:** a PNG, JPEG, WebP or GIF image, a
  Mermaid diagram (`.mmd`), a Vega-Lite chart (`.chart.json`) or a table (`.csv`). A renamed file
  is refused. SVG is not an image here: it can carry script.
- A diagram, a chart or a table asked for directly is plain text to save, never something a
  browser acts on.

**In the code:** `core/site/doc.go` (`ResourceName`), `core/site/resource.go` (`ResourceType`).

## A site's configuration is checked whole

**Decided:** an administrator sets a site's configuration with `site.set`, written in YAML. The
whole configuration is checked before it is stored, and a refused one changes nothing.

- **Unknown keys are refused,** as are a second document and anchors or aliases, so a small file
  cannot expand. The limit is 16 KiB.
- **No value is markup.**
  - A colour is `#` and six hexadecimal digits.
  - `font` is `serif`, `sans` or `mono`, and `width` is `narrow` or `wide`.
  - `logo` is the plain name of an image.
  - `theme` is one the kit ships, or the name of a theme of this host's.
  - Text is printable, on one line, and bounded.
  - A navigation link goes to a path of the site or to an `https://` address with no
    credentials.
- **It is stored as JSON** with its defaults filled in, and that is what the builder is given.
- **A content host is no site's host,** and no other site's content host. A site cannot be added
  on a content host either: an active document there would otherwise run on a page's origin.
- The audit entry says what changed: the configuration, or the content host. It never holds the
  configuration's text.

**In the code:** `core/site/config.go`; `site.set` and `site.get` in `core/site/module.go`.

## A page's address is the kit's, its look a layout's

**Decided:** the kit's pages choose which addresses a site has, and hand each to one of three
layouts: `Article.astro` for a document, `List.astro` for a folder, `Home.astro` for the home page.
For each, the kit takes the file of that name from a theme of the owner's when the build was given
one (`site/src/theme/layouts/`), and its own otherwise.

- **A layout leans on names, not on paths:** `kit:input` (what is published), `kit:Base` (the
  kit's frame), `kit:Head` (its head alone). The kit's own layouts use the same three.
- **The kit's stylesheet belongs to its frame.** `Base.astro` links it itself. Imported, it would be on
  every page of a route, and under the pages of a theme with a frame of its own.
- **A theme's images and fonts are served under `/_theme/`,** copied once Astro is done, which
  empties the output as it begins. Nothing else of a theme is copied.
- **A held document is laid out by the kit:** its build is never given a theme.

**In the code:** `site/astro.config.mjs`, `copyThemeAssets` in `app/sitekit.go`.

## A theme is the host's, and a site names it

**Decided:** an administrator puts a folder of this host in as a theme (`site.theme.put`), under a name
of its own. It is kept in the store, whole, and any site of the host may name it in its configuration.

- **A theme is code,** and runs in the builder's container alone, with the public input. It decides how
  a page looks: [which files a build writes](#a-build-writes-what-the-core-said-and-no-more) is the
  core's word, and the output check holds its pages as it holds the kit's.
- **Its folder is a stranger's.** `layouts/`, `components/`, `styles/` and `assets/`, one level deep,
  each with its types of file; at most 500 files and 5 MiB. Each entry is opened by its name in the open
  folder, and nothing it links to. Anything else in it, and the whole folder is refused. A `README.md`
  beside the four is the owner's, and is not kept.
- **A held document's build is given no theme.** The job's own folder is the only thing that decides a
  mount, and only a build of the public pages writes one. A theme could copy what it is given into what
  it writes.
- **A theme put again leaves no site behind.** The files are replaced and a build is asked for, of every
  site that names it, in one transaction. A core that stops right after finds those builds owed.
- **A configuration names a theme and does not look for it.** Whether the theme is there is asked when
  the configuration is set, and the site's use of it is a row of its own, which a removal meets: a theme
  in use is not removed, and the refusal names the sites. Whoever sets, puts or removes takes the
  theme's row first, so of two at once the second sees what the first did.
- **What is wrong with a theme is said in its own words:** the file, the line and the cause that Astro
  names, or that the build ran out of its time or its memory. The kit's own stack is left out.
- **The kit's container is what holds a theme,** and not a rule on what it may import. A theme can read
  the files of its build's container, by `node:fs` too. There is the public input, and nothing else of the
  host's sites.
- **One starts from the kit's own layouts:** `autopanel --site-theme-new` writes them, unchanged, from the
  tree that the release's image is built from. A theme of the owner's has the journal's look where it
  leaves the kit's frame as it is, and `Base` takes `look` for the other. They import by the kit's names (`kit:input`, `kit:Base`,
  `kit:Head`), which a theme has too.
- **In the panel** (Sites › Themes) a theme is taken from a folder in the file browser that a stack is
  taken from, and a site's theme is set by itself: `site.set` takes `theme`, and the rest of the
  configuration stays.
- **Going back to an AutoPanel without themes** gives such a site the kit's journal and a build of its
  pages, and leaves the rest of its configuration.

**In the code:** `core/site/theme.go`, `store/themes.go`, `host/site/theme.go` (the folder, read);
`TestAThemeFromItsFolderToAPage`, `TestASettingMeetsAThemesChange`.

## A search reads a file that no theme had a hand in

**Decided:** a site's search runs in its reader's browser, over one file of the public documents' words.
The server answers two files more and is asked nothing.

- **The index is made by a job of its own** (`--site-index`), in the builder's container, with the public
  documents and no theme. It starts no Astro. The core checks the file (`CheckIndex`: one file, its
  shape, its bounds, each document a public one of this build) and puts it into the pages' output itself.
  A theme runs in the pages' build and could write a file of the right shape: so that path is in no plan,
  and a build that writes there is refused.
- **Words, not markup:** what a page shows its reader, a line a block. No diagram's source, no script, and
  of a document that runs its scripts the title alone. The file holds every `<`, `>` and `&` as an escape,
  and the script puts each string on the page as text.
- **Bounds:** 64 KiB of one document, 4 MiB of the file. The newest are kept when they do not all fit,
  and the page says how many it does not look through, and that of a long document it reads the beginning.
  At that size an answer takes under 10 ms in Chromium, Firefox and WebKit, and 32 at worst in a Chromium
  slowed six times; the job adds a few seconds to a build.
- **The search page is at `/_search/`,** where no folder and no document can be: a slug begins with a letter
  or a digit. It is a page of the plan, for a site that has a public document.
- **It alone may load the search's script,** by its path and its integrity, deferred, once. Its policy
  lets the script ask for one address, the index's. All three browsers hold a path in `connect-src`: the
  home page, a held document's address and another host are refused. Each other page's policy is as it was.
- **It has no input in its markup,** which the check refuses on every page: the script makes it.
- **The words are in the address after `#`,** which a browser sends to nobody. So a search can be shared,
  and is in no log of the server's.
- **What is not public is not in it:** the job was given no other document. An author's own link to one is
  in that page's text, as it was before.

**In the code:** `core/site/search.go`, `app/siteindex.go`, `app/sitekit_search.js`,
`site/src/layouts/Search.astro`, `searchPolicy` in `host/site/serve.go`.

## A document's links are worked out while its build renders it

**Decided:** under a public document are the documents it links to, those that link to it, and a still picture of
both. The renderer finds them in the bodies it has just made, each address resolved against its page's own.

- **Only documents of this build are named.** The build is told of no other, so a list or a picture can't
  name one. A link that an author wrote to a document that isn't public stays on the page as written, its
  words and its address: what an author writes in a public document is public.
- **What counts:** a link to another document's page on the site's own host, once, wherever in that page it
  points. An image's address, a folder's page, another host and the page itself don't.
- **An `.html` document's own links are not read:** its body is a frame, and the links in it lead nowhere. It can be
  linked to.
- **Bounds:** 100 in each list and 12 on each side of the picture. Without the first, a site whose documents
  all link to each other would grow with the square of their number, past what a site may hold.
- **The picture is lines, circles and text,** drawn by the binary. A graph to drag would put a script on every
  page. It is hidden from a screen reader, which has the lists.
- **A held document has none:** it is built alone.

**In the code:** `app/sitelinks.go`, `links` in `site/src/lib/input.ts`, `site/src/layouts/Article.astro`.

## What a build wrote is checked before it is served

**Decided:** a build's output is untrusted, because a theme is code and the builder ran it. The
core checks the whole output before any of it is served, and one file that breaks a rule fails
the whole build.

- **It looks before it reads.** It walks the output through a root-scoped handle, looking at each
  entry without following it. A symbolic link, a pipe, a socket or a device fails the build
  before any file is opened. Depth, the number of files, each file's size and the site's total are
  bounded. A hidden name (one starting with `.`) is refused.
- **Only what a site serves:** `.html`, `.css`, `.xml`, `.txt`, PNG, JPEG, WebP and GIF images,
  and WOFF and WOFF2 fonts. Each image and font must start with the bytes its type has.
- **A page is parsed, not searched,** so prose or a code block about `<script>` passes, and markup
  hidden behind entities does not. A page may not hold a script, a style element or attribute, an
  event attribute, a form, an input other than a task list's disabled checkbox, a frame, an
  object, a base, a `meta http-equiv`, MathML, or a `<link>` that preloads or connects anywhere.
  - Whatever the browser fetches (an image, a stylesheet, a `srcset`) must be a path of the site.
  - A link may go to a path of the site, or to an `http`, `https` or `mailto` address.
  - The rules apply to addresses as a browser reads them: tabs and newlines removed, entities
    decoded, and `//host` or a backslash taken as another host.
- **The exceptions are exact.**
  - A page the renderer says has a Mermaid diagram may load the kit's two scripts: their own
    paths, with their integrity values, deferred, each once. The two are in the binary (Mermaid
    12.1.0 as AutoDoc's export vendors it, pinned by its tarball's integrity, and the kit's own
    start that draws a page's diagrams): `--site-build` writes them into the output at `/_kit/`,
    and the core takes their integrity from its own copy. A core and a kit image of different
    releases fail closed: the check does not know the other's scripts.
  - A document's inert copy (`_doc.html`) is shown in a frame with `sandbox=""`, and only if the
    build made it. The copy may have its own styles.
  - An active document is shown from the content host, in a frame allowed scripts and nothing
    more.
- **Inline SVG is what the chart writers draw:** its shapes, clips, gradients and labels (placed
  by `text-anchor` and a central baseline), with `url()` only to a fragment of the same drawing.
  There is no script, `foreignObject`, `use`, `image`, link, animation or style. The test fixtures
  are charts made by golib's own writers (`core/site/testdata/charts`, and each fixture spec drawn
  by `chart/vegalite`, the renderer's).
- **A stylesheet is read as CSS reads it:** comments skipped, and escapes and strings decoded. An
  `@import`, a `url()` that is not a path of the site, and the functions that load without
  `url()` are refused.
- **The feed and the sitemap** must be well formed, with no document type, no instruction other
  than the XML declaration, and only RSS, Atom and sitemap elements.

**In the code:** `core/site/check.go` (the walk), `core/site/check_page.go` (the rules);
`core/site/check_test.go`.

## A build writes what the core said, and no more

**Decided:** before a build of a site's public pages runs, the core says every file it is to write,
from what it gives it. The output is held to that: one file or folder more, one missing, or a file
of a document's that is not what was published, and the build fails.

- **Why:** the serving process answers any file that is there, and asks the core about a held
  document only when nothing is. A safe page a theme wrote at a protected document's address would
  pass every rule about what a page may hold, and stand in that document's place.
- **What is said, by name:** the home page, a page for each public folder and document, each
  document's images, the inert copy of an `.html` document, the active documents, and the kit's own
  files: the look, the feed, the sitemap, `robots.txt` and the two scripts. Where the core holds the
  content (an image, an inert copy, an active document) it is compared byte for byte.
- **Two folders are free,** each for one kind and with no folder in it: `_astro/` for the bundler's
  stylesheets, `_theme/` for a theme's images and fonts.
- **A folder is looked at too,** an empty one as well. And the serving process sends a reader on to
  `/x/` only when `x` holds a page: a folder without one is a path nothing is at.
- **A held document's build is not held to it:** of that output the core keeps the files it expects
  and nothing else.

**In the code:** `core/site/plan.go`; `TestABuildWritesWhatTheCoreSaidAndNoMore`. A kit that writes
one more file of its own names it in `kitFiles`.

## The new pages replace the old in one system call

**Decided:** a build runs in a work directory beside the live ones, on the same file system.

- **Each build starts empty.** It never sees another build's input, output or scratch. Its input
  is the core's, and only its output directory is the builder's.
- **Once the build has exited, its output is taken away** before anything in it is looked at. The
  work directory becomes the core's, mode `0700`, so no path reaches the output. After the check,
  every entry becomes the core's, `0755` or `0644`, and no link is followed.
- **The swap is one `renameat2` exchange:** a reader gets the old pages or the new ones, never a
  missing directory or a mix. The first build of a site is a rename onto a name nothing holds.
- **The old pages are kept, closed off, until the next build begins,** so a request that opened
  them a moment before the swap still reads them whole.

**In the code:** `host/site/files.go`; `TestTheSwapIsAtomic` reads continuously from four readers
during 100 swaps.

## A build runs as its own user, in a container with no network

**Decided:** the build runs as `ap-site` under that user's own systemd, as a stack's pull does. It
is not a child of the core, so its memory is not counted against the core.

- **The unit is collected when it ends,** its control group killed with it, so nothing the build
  started outlives it and writes to the output after the core has taken it away. The unit has a
  memory ceiling of its own, above the container's.
- **The container:**
  - no network, a read-only root, no capability, no new privilege;
  - at most 512 MB of memory and no swap, 256 processes, 120 seconds, no file over 10 MiB, and
    64 MB of scratch in `/tmp`;
  - the input and a theme read-only; the output is the one place it writes;
  - it never pulls: the image is prepared beforehand, by its digest, and named by digest every time.
- **`site` is no stack's name.** A stack runs as `ap-` and its name, and would get the builder's
  user.
- **The builder is made ready at the first build, and a failure is tried again at the next.** Its
  user and its image are not made at start, so a host with no site never makes them. When that
  fails (the image's registry out of reach, Podman not ready), the failure is that build's answer
  and no later one's: the next build tries again, with no restart of the core.
- **A build works after the host restarts.** The builder runs no container between builds, so
  after a boot its Podman has no namespace; it is made by the builder's own systemd before the
  core asks for the image ([services](services.md#each-stack-is-its-own-user-under-rootless-podman)).

**In the code:** `host/site/builder.go`, `app/sitebuild.go` (`prepare`). `TestARealBuild` runs on
the test VM as root with a small image by digest, and checks from inside the container that the
network, a write outside the output, a write to the input and a file over the limit all fail;
`TestAFailedPreparationIsTriedAgain`.

## The audit log names a document, never its text

**Decided:** every change to a site or a document has its entry, written in the change's own
transaction: the site's host and the node's path, and its level before and after. Never a
title, a body or front matter.

## The serving process reads files and decides nothing else

**Decided:** `autopanel --site` serves every site's live pages on a unix socket for the gate. It
holds no secret, and it decides nothing but which file a request names. A held document's file it
serves only on the core's word ("Held documents", below).

- **`GET` and `HEAD` only;** any other method is `405`. A hidden name, a path outside the site, a
  host with no site and a type outside the output check's list are all `404`.
- **Each request opens the site's directory once** and reads the page and the core's manifest
  through that one handle. A swap between the two cannot give a page the policy of another build.
- **The manifest is the core's,** written after the check. It is a hidden file, which the output
  check refuses in a build's output and the server never serves. It names the pages that may load
  the kit's scripts, and the content host.
- **Each response class has one policy.**
  - A page: `default-src 'none'`, its own styles, images and fonts, frames of itself and the
    content host, no framing, no base, no form.
  - A diagram page: the same, plus `script-src` with the kit's two hashes.
  - An inert document: `sandbox`.
  - Every answer, a refusal included, carries `nosniff` and `no-referrer`.
- Ranges, conditional requests and `HEAD` are HTTP's own (`http.ServeContent`). Pages are cached
  for 5 minutes, refusals not at all. Nothing is logged per request.

**In the code:** `host/site/serve.go`, `app/sitemain.go`.

## The applications' files

**Decided:** the serving process also serves the pages of the browser applications (mail, the
drive, the admin application). They are static files the release installs in
`/usr/local/share/autopanel/apps/`, root's and read-only, with a directory for each kind of
application host: `app` and `admin`. Nothing is built on the host.

- **A release's files are a directory of their own, and `apps` is a link to it.** The installer puts
  the new ones beside the old, then turns the link in one step and removes the old. An upgrade that
  is stopped anywhere leaves a whole release's pages served, and the next run clears the rest.
- **The gate asks for them under a path of its own making,** `/.autopanel-apps/<kind>/<path>`,
  whatever path the browser sent. No browser can ask for that path, and no site has it, since a
  hidden name is never served. The gate has checked who may reach the host first.
- **They are the same for everyone.** No cookie and no token is passed on, and nothing is asked of
  the core. What a page may read or do is decided at each call it makes.
- **A path that names no file is answered with the first page,** since a page has addresses of its
  own that must open when they are typed or reloaded. A path that looks like a file's and is not
  there is `404`: after an upgrade, an old page must not be given HTML for a script.
- **The policy lets a page run its own scripts and nothing else:** no inline script or style,
  nothing from another host, and a frame only of its own host.
- **A file under `assets/` is kept by the browser for good,** because its name changes with its
  content. Every other file is asked for again each time.
- **The process runs while a site exists or an application has a host.**
- **The pages are Svelte, built by the release** (`make apps`), in a container, from the lock
  file's packages and with no package's install script run. The build ends in a check
  (`apps/check.mjs`) that fails it when the bundle holds anything the policy blocks or the process
  does not serve: an inline script or style, `eval`, an address of another host.
- **The admin host has a bundle of its own** (`apps/admin`, built into `dist/admin`), from the same
  sign-in and the same rules. The members' pages hold nothing of it, and neither does their host.
- **The first page signs a person in.** It asks whether there is a session, and shows the form when
  there is none. The session's cookie is one no script can read; the page keeps the second token in
  memory alone, and asks for it again after a reload. A person whose passphrase was set for them
  changes it before anything else is shown. That is the core's rule: the page only shows it.
- **A build from source has no pages** unless `make apps` was run first.
- **What every application's page is given** (`apps/src/lib/`), so that there is one of each:
  - **The session** (`session.js`): a call of a verb, and a file sent with its progress. The token
    goes with both and is never handed to a page.
  - **A session that ends does not lose the page.** The sign-in is shown in its place, and the page
    is kept, hidden. The same person signing in again gets it back as it was, and work that stopped
    is told to go on. Another person never sees it: their page is made anew. The sign-in is a modal
    dialog there, opened last: with a question of the page's own open, a browser would let nobody
    type into it otherwise.
  - **Addresses** (`router.js`): a page goes from one to the next without a reload, and never to an
    address that is not its own. After a change the heading has the focus.
  - **Six languages** (`speech.js`, `words/`), the panel's, chosen by the browser's setting. The
    build fails when a language lacks a key, a value or a plural form, and when a page holds words
    of its own. A refusal the page has no words for is said in the core's, in English.
- **`GET /v1/session` and the sign-in say which applications there are** (`apps`), by name, for the
  menu alone: an application that is not named still answers for itself at each call.

**In the code:** `host/site/apps.go`, `host/gate/apps.go` (`serveAppFile`), `app/siteconf.go`
(`siteWanted`); `TestTheApplicationsFilesAreServed`,
`TestAnApplicationsFilesAreAskedOfTheServingProcess`,
`TestTheServingProcessIsWantedForASiteOrAnApplication`.

## A build sees public documents only, and is one of a kind at a time

**Decided:** the core builds a site's public pages from its public documents, one build at a time
on the host. A build starts two seconds after the last change, so an article and its ten images
are one build.

- **The public job's input is a snapshot of public documents.** A held document's text, files and
  front matter are in no public job's input (it is built alone: "Held documents", below). The snapshot names each source and file by its digest. If one
  has changed by the time it is read, the build is superseded, never a mix, and the build
  already owed reads the change.
- **The core chooses each page's path,** and gives it to the kit in `build.json`.
- **The core decides which pages draw diagrams,** from its own reading of the sources: a
  `mermaid` fence, or a `.mmd` among the document's files. Only those pages may load the kit's
  scripts, by the output check and by the page's policy.
- **Withdrawing something public takes the pages down before the publish answers:** a level
  lowered, or a public document removed. Every path of the site answers `503` until a build
  passes. A theme may have copied the text anywhere, so none of the old pages is served. A build
  that was running when the withdrawal happened carries the old security generation, and is
  discarded.
- **A failed build leaves what was served,** or leaves the site down if it was down, and its
  reason is kept. Publishing again asks for a new build. When the core starts, it runs every build
  that is owed.
- **`site.status`** answers `build` (the newest asked for), `live_build` (the one served),
  `state` (`waiting`, `building`, `live`, `failed` or `down`) and the last failure. A change made
  in build N is live once `live_build` is N or more.

**In the code:** `core/site/build.go`, `app/sitebuild.go`; `core/site/build_test.go`.

## Held documents are built alone, and served on the core's word

**Decided:** a document that is not public in effect (itself, or a folder above it, is
`protected`, `internal` or `private`) is built in a job of its own, kept apart from the public
pages, and served only after the core has answered that the reader may have it.

- **A chain needs one kind of proof.** A passphrase is proved on the site's host and a membership
  on the app host, and no one request carries both. So a protected folder or document cannot be
  above or below an internal or private one: a publish, a level's change or a move that would
  make such a chain is refused (`site.mixed_levels`), checked over the whole subtree.
- **A held document is built alone.** Its job's input is that document, its files, the site's
  configuration and the kit: nothing of any other document. The workspace is fresh for each job.
  - Its page is the kit's own layout with the site's look. It has no canonical address, no feed
    link and is marked `noindex`; its links to the site go to the site's host by full address.
  - Everything it loads is under its own address (its stylesheets, the kit's scripts), so a
    held page needs nothing of the public pages.
  - Of the job's output the core keeps the files it expects: the page, the look, an `.html`
    document's inert copy, the document's images, the kit's own files. A feed or any other file
    the job wrote is not kept.
  - The output check reads a held job's output as it reads a public one.
- **Only what changed is built.** The public job runs when the public pages' input changed; a
  held document's job when its own did (its content, its address, the site's configuration, the
  kit). A change from `internal` to `private` builds nothing: the page does not hold who may
  read it.
- **A held folder has no page.** Its address answers as a missing page; what a reader may open
  in it is `site.node.list`'s answer.
- **Where the files are:** `<site dir>/.held/<site host>/<node>/<build>/`, the core's, readable
  by the serving process's group and nobody else (directories `0750`, files `0640`). No request's
  path names a file there.
- **The serving process asks the core** on a socket of its own
  (`/run/autopanel-site-auth/auth.sock`): the socket is the serving process's user's alone
  (`0600`), and the core checks the peer's user. One question and one answer a connection, 8 KiB
  each, 2 seconds, 16 at once.
  - The question: where the request arrived (the site's host or the app host), its host, path
    and method, and one cookie by name (the app host's session). Nothing else of the request.
  - **The core decides from its own records:** which node the address names, whose session it
    is (found valid at that moment, for an enabled user), and whether the table lets them read
    every folder above the node and the node. It answers the one file to serve.
  - **Every refusal is the public missing page,** byte for byte: no such node, no session, not
    allowed, not built yet, a held folder. The redirect to an address with its slash is said
    only to a reader who may read it.
  - A read that only an administrator's role allows is written to the audit log first; if it
    cannot be written, the answer is the missing page.
  - **With no answer the reader gets `503`.** No answer is never an allow, and none is
    remembered. Public pages are served with the core away.
- **A held answer is never cached:** `Cache-Control: private, no-store`, on the page and on every
  file of it. The page's policy is a public page's.
- **A miss on a site's own host** asks the core only while the site has a protected node. When
  the core says it has none, the serving process answers misses itself for 30 seconds.
- **On the app host,** `GET` and `HEAD` under `/s/` go from the gate to the serving process, as a
  proxied request under the gate's limits; the app host's source ranges and its rate limit hold
  first. The gate reads no cookie.
- **What this changes for the serving process:** it can read every held file, and it carries a
  reader's session cookie to the core. If it were taken over, held documents could be read and a
  session replayed while that lasted. Its unit's confinement is unchanged; it gains this socket.
- **A link from another site arrives without the session** (the cookie is `SameSite=Strict`), so
  an internal document opened from an email shows the missing page until it is opened from the
  app host itself, or reloaded.

**In the code:** `core/site/surface.go`, `core/site/read.go`, `core/site/build.go` (`buildHeld`),
`host/site/held.go`, `host/site/auth.go`, `host/site/serve.go` (`held`), `app/siteauth.go`,
`host/gate/apps.go` (`serveSiteDoc`); migration 000012.

## A protected node is opened by its passphrase

**Decided:** a protected folder or document is read by whoever gives its passphrase on the site.
Protected means gated, not hidden: its address shows a form.

- **Setting it:** `site.node.protect {site, path, passphrase}`, by the node's owner or an
  administrator, on the control socket only (never the HTTPS API, never a browser session).
  `site.node.unprotect` removes it. At least 12 characters and none of the common ones. The store
  keeps an Argon2id verifier, never the passphrase. Until one is set, nobody is let in.
- **A grant:** giving the passphrase puts an opaque value in a cookie
  (`__Host-ap_g0` to `g7`: `Secure`, `HttpOnly`, `SameSite=Lax`, 12 hours); the store keeps its
  hash, the node, and the passphrase's generation. A browser keeps eight; a ninth takes the
  place of the oldest. A site keeps 20,000; expired ones are removed.
- **What a grant opens:** the node it was given for. A protected folder's grant opens what the
  folder holds that is public. A protected document inside a protected folder has a passphrase
  of its own, asked of a reader who is past the folder's.
- **What ends a grant:** 12 hours; a new passphrase, or its removal; the node leaving
  `protected`. A document moved out of the folder is no longer opened by the folder's grant,
  because a grant is judged against the tree as it is at each request.
- **The form** is the core's own page, with nothing of the node in it. It is bound to the node,
  its passphrase's generation and the browser it was given to (a cookie, `__Host-ap_u`): a form
  made for another node, another passphrase or another browser is refused. The form's key is
  made when the core starts, so a form does not outlive it.
- **The post** (`POST /_unlock/<node>` on the site's host, 4 KiB at most) is refused unless it
  comes from the site's own page (`Origin`, and `Sec-Fetch-Site` when sent).
- **Limits:**
  - 5 attempts a minute from one address, and from one IPv6 /64;
  - one passphrase is checked at a time, with 8 waiting; more are told to try again shortly.
    This is apart from the login's own, so unlocks cannot delay a login;
  - 30 failures in an hour on one node slow it to one attempt a minute for everyone new. **A
    reader who is in stays in:** no number of failures locks the node.
- **Every attempt is written to the audit log before the passphrase is tried:** the node and the
  address, never the passphrase. If the entry cannot be written, it is not tried.
- Nothing of a passphrase is in an address, a build's input, a status, an error or a log.
- **A bearer:** whoever holds the cookie reads, as whoever knows the passphrase does.

**In the code:** `core/site/protect.go`, `core/site/read.go`, `host/site/serve.go` (`unlock`,
`form`); `core/site/protect_test.go`.

## The gate reaches a site through a route only the core makes

**Decided:** each site is a route in the gate's table that the core makes and never stores. Its
upstream is `site:`, which the gate serves from the serving process's socket. The gate learns
that socket's path when it starts, never from a route.

- **A stored route cannot be a site's.** `site:` is accepted only on a route the core made (a
  negative ID; a stored route's is positive), and only with the path `/`. So no route can name a
  socket, edit a site's route or outlive its site.
- **A site's host is its own.** No stored route may hold a site's host or content host, and a site
  cannot take a host that a route, the mail host or the API holds. Because the table holds the
  site's host, the site's certificate works as any route's does.
- **The serving process runs as `autopanel-site`,** never in the gate's group, which reaches the
  core's link socket. Its socket is in `/run/autopanel-site`, a directory that belongs to the
  gate's group, mode `2750`: the gate can pass through it and nobody else can, and the socket
  takes that group, mode `0660`.
- **The gate holds a site's connections as an upstream's:** the same fixed buffers, a dial
  timeout, the in-flight cap, and an idle pool of 8 that the memory ledger counts.
- **An upgrade stops the serving process with the gate,** so the core starts both again on the new
  binary.
- **Its unit** (`deploy/autopanel-site.service`): no network but loopback, only unix sockets, a
  read-only root, the pages read-only, the core's state and keys out of reach, no capability,
  64 tasks, and 24 MB of memory. The core starts it while a site exists and stops it after the last one goes.
  A core that is down leaves the pages served.
- **The pages are in `/var/lib/autopanel-site`,** not under the core's own state, which the
  serving process must not be able to enter.

**In the code:** `SiteRoute` and `IsSite` in `core/gate/route.go`, the site transport in
`host/gate/gate.go`, `app/siteconf.go`, `deploy/autopanel-site.service`, `install.sh`.
`TestASitesRouteIsServedFromItsSocket` serves a route from a real unix socket. On the test VM the
unit served the gate's user and refused another, with only a loopback interface and about 4 MB of
memory.

## A diagram is drawn under the page's own policy

**Decided:** a page that draws a Mermaid diagram keeps the policy every page has for styles,
`style-src 'self'`: no inline style is allowed, on a diagram page or any other. The kit's start
script has Mermaid's styles reach the page another way.

**Why it needs one:** Mermaid writes a `<style>` element into each diagram, sets a `style`
attribute on many of its elements, and inserts markup that carries both. The policy refuses all
three, and what is left is drawn in black: a flowchart, a state diagram, an entity diagram or a
Gantt chart cannot be read. No hash can allow them: a diagram's style text holds its own id, so it
is different every time, and a hash never covers a style attribute. Putting the styles back after
Mermaid has drawn is not enough either, because Mermaid measures its text with them in force:
labels come out cut and misplaced.

**What the start does, while Mermaid draws and no longer:**

- **A diagram's `<style>` element is kept out of the page.** Its rules are read into a stylesheet
  the script constructs, and only the rules whose every selector begins with that diagram's own
  id are kept, with its keyframes. A rule for the page, for another diagram, or a list that names
  anything else is dropped whole: a diagram's `themeCSS` cannot restyle the page.
- **A `style` attribute becomes the element's own declarations,** set through the CSS object
  model.
- **Markup carries both under other names** when Mermaid reads it back, has it parsed (its
  sanitiser parses in a document of its own) or inserts it; once the markup is in the page the
  declarations are put back, and a `<style>` element that came as markup is removed.
  The script reads markup as the HTML parser does, so it names the attributes the parser will and
  nothing else.
  - **In a tag:** a `style` attribute after a space, a solidus or a closing quote, with or without
    spaces around its `=`, with a quoted value, an unquoted one or none.
  - **What the parser reads as text stays as its author wrote it:** what a `textarea`, a `title`,
    an `xmp` and the like hold, a comment to its `-->`, a CDATA section to its `]]>`. A label that
    shows markup in a `textarea` shows it unchanged.
  - **So does what the parser makes a comment of, and a script's text to the end the parser gives
    it.** `<?` and `</` before what is no letter are comments to the first `>`. Inside a script,
    `<!--` opens a part where a second `<script` opens and closes without ending the first.
    Nobody sees either: a comment is not shown and a label's scripts are removed. They are read
    this way so that the sentence above holds with no exception.
  - **Where it cannot tell, it leaves the markup alone.** There are four such places. The parser
    reads a `title` or a `script` inside an `svg` as markup; it reads what a `noscript` holds as
    markup when scripting is off, as it is in a document a parser makes for itself; and it reads
    a CDATA section outside an `svg` as a comment. The script does not follow these: it takes
    each for text. A style it left is refused by the policy and the browser reports it, as for
    every style before this script. It never changes an author's text to be safe.

  Before the script read markup this way, one engine reported a refusal for a label written
  `style = '…'`, and a label's `textarea` showed `data-ap-style` where `style` was written.
- **Every method it changed is restored** when Mermaid is done, or has failed.

**A diagram's box contains its layout and its paint** (`contain: layout paint`, set by the script
and by the kit's stylesheet). A label's own style now applies, as in AutoDoc's export, so a label
styled to cover the page must not be able to: in one engine it could, without this.

**Mermaid stays in strict security,** never starts on load, and takes its theme from the page.

**What was shown, in Chromium, Firefox and WebKit** against the pinned Mermaid, on a page with
the policy as served: seven kinds of diagram drawn as Mermaid draws them, and no policy violation
reported; a label with markup, a `click` directive, an `init` directive asking for loose security,
`themeCSS` written to leave its scope, a label styled to cover the page and a 10,000-edge graph do
nothing but be refused by Mermaid itself; with either script's bytes changed, neither runs.
WebKit is the engine, not Safari itself.

**What is not promised:** a browser without constructed stylesheets draws the shapes without
Mermaid's theme, as before. A Mermaid release that writes its styles in a new way needs the three
engines run again before it is pinned.

**In the code:** `app/sitekit_mermaid.js` (the start, embedded), `app/sitekit.go`
(`kitScriptFiles`), `site/src/styles/Base.css`; `app/sitekit_mermaid_test.mjs` (the start against
a page of plain objects, run by CI in the kit's own Node), `TestTheStartScriptIsTheKitsOwn`.

## The site kit: Astro, in an image of its own

**Decided:** a site's pages are laid out by the site kit, an Astro project in `site/`. It runs in
the builder's container, from an image pinned by digest (`site/Containerfile`).

- **A release publishes its kit image and names it in its binaries.** The release builds the
  image for amd64 and arm64, each on a runner of that architecture, pushes both to the registry
  under one name, and builds every binary with that name's digest in it (`app.SiteKit`). A host
  that installs the release needs to name nothing: at its first build the core has the builder's
  user pull that image, by digest.
  - **Why the digest is in the binary:** the image holds the same two scripts the binary checks a
    build against. An image of another release fails closed, so the pair must not be the
    administrator's to match by hand.
  - **The order of a release:** the tests, then the image, then the binaries, then the release.
    Nothing is published before the tests pass. The release stops before its binaries are built
    when the image cannot be pulled without a login: a host pulls it with none.
  - **`AUTOPANEL_SITE_KIT` names another image,** by digest too (`name@sha256:…`): one built
    from the repository on a host with no way to the registry, or a kit of the owner's.
    `autopanel --site-kit` prints which image a binary would use.
  - **A build that is no release names none,** and with no image named the core builds no site.

- **Its inputs are the core's:** `/input/site.json` (the configuration), `/input/build.json` (the
  public folders and documents, at the paths the core chose, and the site's host), and each
  document's source and files. The input is mounted outside the project, so Astro never reads it
  as content of its own.
- **`autopanel --site-build` is the container's entrypoint.** It renders each body into a fragment
  on the scratch, then runs Astro.
- **A Markdown body (md, xmd) is rendered by AutoDoc's `Fragment`** (`core/export`): the body
  alone, with no page, no inline script and no stylesheet. Raw HTML in the Markdown is escaped.
  - **Its embeds** (a diagram, a chart, a table, an image) are read from the document's own files
    and nowhere else.
  - **Every URL goes through the site's rule:** a fragment, a path on the site, or an `http`,
    `https` or `mailto` address; anything else (`javascript:`, `data:`, `//host`, a backslash or
    a control character) is dropped, a link keeping its text and an image its alt.
  - **A chart is inline SVG** drawn by golib's `chart/vegalite` (no GUI, no cgo, no fonts: labels
    are measured by an approximation of a sans-serif); one it cannot draw stays its source.
  - **The bounds that are AutoPanel's:** 50 diagrams and charts a document, 64 KiB a Mermaid
    diagram's source, 256 KiB a chart's spec, 4 MiB a rendered body; past any, the build fails and
    names the document. A table's (1,000 rows shown) and an embed's (1 MiB) are `Fragment`'s.
  - **An `.html` document is shown as an inert copy,** in a frame that allows nothing
    (`sandbox=""`). The copy is made by a list of what is kept:
    - kept: text, headings, lists, tables, quotes, code, images of this site, the document's own
      styles (a style sheet or a `style` attribute the output check's CSS rule passes);
    - removed with what they hold: scripts, frames, objects, a form's controls, audio and video,
      SVG and MathML, `<link>`, `<meta>` and `<base>`;
    - removed, keeping what they hold: any other element the list does not name;
    - removed: event attributes, and every attribute not listed for its element.
    - **A link works only inside the document** (`#…`). The frame may go nowhere, so any other
      address is moved to the link's `title`, where a reader can read it.
    - The frame takes most of the window's height: without a script it cannot fit itself to what
      it holds.
  - **An active `.html` document runs its scripts, from the content host only.** `active: true`
    at publish; public documents only.
    - Its page on the site holds a frame of `https://<content host>/<address>/` with
      `sandbox="allow-scripts"`: the document has no origin, so it reads no page, cookie or
      storage of the site's.
    - The content host serves the document as it was published, and nothing else of the site. It
      sets no cookie and answers with
      `Content-Security-Policy: sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; form-action 'none'; base-uri 'none'; frame-ancestors https://<site host>`,
      on a direct load as in a frame. So the document loads nothing from anywhere: its scripts,
      styles and images are its own, inline.
    - The build puts each active document under `_active/`, and the output check passes a file
      there only when it is, byte for byte, what the core holds. The site's own host serves
      nothing under `_active/`.
    - **A site needs a content host first** (`site.set` with `content_host`): without one an
      active document is refused, and the content host is not cleared while a document needs it.
    - A script can still navigate its own frame, and so send what it holds elsewhere. What it
      holds is the document, which is public.
- **What it makes:**
  - the home page, a page at each document's and each folder's address, and a folder's page
    listing its public children;
  - `feed.xml`, `sitemap.xml` and `robots.txt`;
  - `look.css`, CSS variables made from the configuration's checked values.
- **Pages carry no script and no style of their own:** `inlineStylesheets: 'never'`, and Astro's own
  content security policy is off (it would be a `<meta http-equiv>`). The serving process sets the
  policy as a header.
- **The image:**
  - Its bases are pinned by digest and taken only once they're a week old.
  - Astro is pinned to an exact version.
  - `npm ci` runs with install scripts off.
  - Three packages beneath svgo are overridden in `site/package.json` to the versions that fix
    their advisories: css-select 7.0.0, css-what 8.1.0 and domutils 4.1.2. svgo 4.1.0, the newest,
    asks for css-select 6, whose domutils has no fixed release. Only svgo reaches them, and Astro
    loads svgo only for a feature the kit does not turn on; svgo gives the same output with them.
    The override goes when svgo asks for the fixed versions itself.
  - The final stage has no npm, npx, corepack, yarn, curl or git.
- **Astro's compiler runs as WebAssembly.** Its native build needs AVX2: on a server without it (an
  Ivy Bridge Xeon, an `x86-64-v2` VM) it dies with an illegal instruction as it loads. So the
  native build is removed from the image and the WebAssembly build is used.
- The project is read-only in the container. Astro's generated types go to a small scratch of
  their own (`/site/.astro`), its cache to `/tmp`.

**In the code:** `site/`, `app/sitekit.go`. `TestTheKitBuildsASite` runs as root on the test VM with
the image built there. It publishes through the verbs, builds in the container, checks the output,
swaps it live and reads it from the serving process. A private document is nowhere in it.
