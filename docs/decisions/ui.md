# The admin screen

How the terminal admin screen (`autopanel --ui`) is laid out, and why it looks the way it does.

## The main screen is tiled widgets

**Decided:** the main screen is a set of widgets that share the window, each a tile of golib's
`TileManager`: Host (CPU, memory, swap, disk, load, uptime), Network (each interface's rates and
totals), Stacks (each container's state, health and memory), Traffic (the gate's requests and the
domains), Certificates (the certificate service in use and the hosts it issues for), Ports (the
listening sockets) and Activity (the newest audit entries). Each widget reads its verb again every
five seconds while it is shown. A read that fails is one line in the widget, which keeps what it
last showed.

**Why tiles:** an administrator opens the panel to see how the host is doing, so that is the
first screen. A tile manager gives every widget a place without overlap, and the user moves and
resizes them with Alt-drags. A table of facts about the panel itself told the user little.

**The Mail widget starts hidden,** its icon in the dock; View › Mail or the icon shows it. A small
terminal's screen is full with the other seven. It says whether mail is ready, how many messages
wait to leave and how many of them are failing, how old the oldest is, and how many DNS records
are not ok; its table is the failing messages, oldest first, and a row's reason shows in the
status line. It reads every 30 seconds, not 5: the daemon asks the mail server about its queue no
more often than that. A user whose role may not read the queue sees the state and the records.

### The newsletter shows samples until there is a source

**Decided:** the main screen has a Newsletter widget for what the project says about AutoPanel: a
release, a security notice, the changelog. **Nothing is fetched yet.** It shows three items
compiled into the panel, one of each kind, each with "(sample)" in its title and under a line
that says they are samples. The screen and the shape of an item (`NewsItem`: its kind, its title,
its body's lines, when it was published) are settled before there is a source to fill them.

- **It starts hidden,** as the Mail widget does: samples do not take the first screen. View ›
  Newsletter or its icon shows it, and it then takes the screen's left side, top to bottom.
- **It reads nothing,** so it costs the daemon nothing, shown or hidden.
- **An item is text and nothing else.** Nothing in it is run, followed or read as markup. Control
  characters are dropped before a row is made, the escape that begins a terminal's orders among
  them, and so are the characters that turn a line's direction round; a tab is a space. A line is
  cut at 200 characters, a body at six lines and the list at five items. A later source's words
  are a stranger's, and the panel is often run as root.
- **It is text that wraps, not a table.** A table cut its titles short on a terminal of 120
  columns; wrapped, the same items read whole at 90. It does not scroll, which is why the list
  is cut at five: when there is a source, the newest come first.
- **Its own words follow the panel's language; an item's are its writer's.** The widget's title,
  its line and the three kinds are translated. A kind the panel does not know shows as written.
- **The fetch is its own decision.** When it is designed: it runs in the core, which already
  dials out for certificates, reads one fixed and signed source, and what it brings is shown as
  above.

**Why a failed read stays in the widget:** the screen reads every few seconds. A dialog for each
failure would stop the screen again and again; a line in the widget says it where it applies.

**Why a hidden widget is not read:** it shows nothing, so its verb would cost the daemon for no
one. The status and the routes are read on every tick, for the status bar.

**Where a widget is** is kept for the session: a theme's reload keeps it. The daemon's preferences
hold only the theme and the language.

**What the widgets do not show yet:** the gate counts requests in total, not by domain, and no verb
lists certificates with their expiry. The Traffic widget says so, and the Certificates widget shows
the certificate service and the hosts the routes serve.

**In the code:** `internal/ui/qml/Main.qml` (the `TileManager`), `internal/ui/widgets.go`
(`poll`, `hostGauges`, `networkRows`), `internal/ui/dock.go` (`widgetSpecs`);
`TestEveryWidgetRendersFromTheDaemon`, `TestAFailedReadShowsInTheWidget`, `TestTheScreenIsReadAgain`.

## Panels are golib's Panel

**Decided:** every panel the menus open (the routes, the domains, the System monitors, the
stacks, a stack's log, the terminal) is golib's `Panel` from `tui.panels`. It floats over the
widgets, moves and resizes with Alt-drags, and closes on `q` or Escape. AutoPanel has no panel
component of its own.

**Why:** one look for every panel, the same as AutoDoc's, kept up to date by golib. A panel of
AutoPanel's own drifted from the toolkit's, with its own window controls and its own line of keys.

**In the code:** `internal/ui/qml/Main.qml`, `internal/ui/dock.go` (`panelSpecs`, `openPanel`);
`TestEveryPanelIsAPanel`.

## The dock replaces the taskbar

**Decided:** the menu bar's right corner is the dock, as in AutoDoc: an icon for each widget, then
one for each open panel. A click hides what is shown and shows what is hidden; a hidden one's icon
is dimmed. Hidden is golib's window minimize: a panel keeps what it holds, and a widget gives its
tile to the ones beside it.

**Why:** the taskbar was a row of its own under the screen, listing only what was minimized. The
dock takes no row, lists everything that can be hidden, and is where AutoDoc's users look already.

**In the code:** `internal/ui/qml/Main.qml` (the `MenuBar`'s `Repeater` over `App.dock`),
`internal/ui/dock.go` (`refreshDock`, `goDock`); `TestTheDockHidesAndShowsAPanel`,
`TestTheDockHidesAndShowsAWidget`.

## A list and what acts on it are two panes

**Decided:** a panel or dialog that lists records and acts on them has two panes: the rows on the
left, the selected row whole on the right, the buttons under both. The stacks, the routes, the
domains, the audit log, the login attempts, the open ports and a stack's review are built this
way. In the stacks panel a button acts on the selected row: a container's row acts on that
service, a stack's row on the whole stack.

**Why:** a row of a table has room for a few short columns, and a record has more to say than
that: an image's digest, a finding's whole sentence, an audit entry's detail. The right pane shows
it whole without a dialog, and the left keeps its place.

**Why a stack's row acts on the whole stack:** the list shows each stack and, under it, its
containers. Acting on what is selected needs no second set of keys for the whole stack.

**In the code:** `internal/ui/qml/Main.qml`, `internal/ui/qml/dialogs/ReviewDialog.qml`,
`internal/ui/monitor.go` (`facts`), `internal/ui/services.go` (`stackRows`, `stackDetail`,
`reviewList`); `TestTheStacksPanel`, `TestTheReviewIsTwoPanes`, `TestSystemMonitors`.

## Access keys replace the help lines

**Decided:** no line of the screen lists keys: no hints row, no line of keys under a panel, no
dialog help text. Each button carries its key as an access key in its label (`&Add…`,
`Close (&q)`), drawn in the accent colour, and says what it does in its tooltip. Help › Keys is the
one place every key is listed.

**Why:** a line of keys is read once and then takes a row for good, and it goes stale when a key
changes. A key in its button's label is where the eye already is, and it cannot disagree with the
button.

**Why the keys still work in a panel:** a panel is not a dialog, and golib presses a button by its
access key only in a dialog. Each panel declares the same letters as shortcuts, and a test holds
every button's letter to its panel's shortcuts. None is `h`, `j`, `k` or `l`, which move a list.

**Why tooltips are the host's text:** golib's `toolTipText` takes plain text, not a catalog
message. The host fills each one from the catalog, in the language shown, and fills them again
when the language changes.

**In the code:** `internal/ui/keys.go` (`keySections`, `tips`), the QML's `Button`s;
`TestNoHelpLineOnAnyScreen`, `TestNoHelpTextInTheSource`, `TestEveryButtonHasAnAccessKeyAndATooltip`,
`TestAButtonsKeyIsItsPanelsKey`, `TestNoPanelKeyMovesAList`.

## Sites are two panels: the sites, and one site's folders

**Decided:** the Sites menu opens two panels. **Sites** lists the sites with where each one's
builds are; it is an administrator's, as listing the sites is. **Documents** shows one site's
folders and documents, a folder at a time, with each one's level and owner.

- **Documents asks for the site's host when the sites cannot be listed.** Whoever may publish need
  not be an administrator, and must still reach their own documents.
- **The panel changes what an owner may change without publishing again:** a level, a share list,
  a passphrase, and it removes. A document's text is never typed in it.
- **A level is typed as its word** (public, protected, internal, private), as a role is.
- **A passphrase goes through the dialog that shows nothing,** and from there to the daemon: it is
  in no source of the screen and no log. A refusal is said in that dialog, which stays open.
- **Level is `v`, not `l`:** a list moves by `h`, `j`, `k` and `l`.

**In the code:** `internal/ui/sites.go`, `qml/Main.qml` (`sitesPanel`, `siteDocsPanel`);
`TestTheSitesPanel`, `TestTheDocumentsPanel`, `TestDocumentsAsksForTheSiteWhenTheSitesAreNotListed`.

## A stack is added from a file browser

**Decided:** Services › Add a stack opens a file browser in the pickers' layout: a path field over
the folder's entries on the left, folders first and a folder that holds a `compose.yaml` marked;
the entry under the cursor on the right. Enter goes into a folder, Backspace goes up. Import takes
a folder that holds a `compose.yaml`, asks the stack's name (the folder's own first), and opens its
review. Nothing is copied until the review is confirmed; closed, it leaves nothing. It starts in the home of the user who ran `sudo`.

**Why:** a stack can be imported from any folder (see
[services](services.md#a-stack-is-imported-from-anywhere)), so the screen has to let the user find
it. A preview beside the list shows what is in a file before it is imported.

**What the preview shows:** only a file inside a stack's folder, with every value of a `.env` and
each secret's value masked; the daemon decides both. For any other file a one-line note says why
nothing is shown. A note never stands in for an error: a folder that cannot be read is said as one.

**In the code:** `internal/ui/browse.go`, `internal/ui/qml/dialogs/BrowseDialog.qml`;
`TestTheFileBrowser`, `TestImportFromTheBrowser`, `TestAnImportLeftAtItsReviewAsksNothingMore`.

## A route's host is a subdomain and a domain

**Decided:** the route form asks for the host in two parts: a subdomain, typed, and a domain,
chosen from the registered ones. The host stored is `subdomain.domain`, or the domain alone. The
upstream is typed, or filled from a port a stack publishes, offered as `http://127.0.0.1:<port>`
under its stack's and service's names.

**Why:** a route's host is under a registered domain (see [routes](routes.md)). Choosing the
domain makes a host under none hard to type by mistake, and the daemon still refuses one.

**In the code:** `internal/ui/routes.go` (`formHost`, `splitHost`, `stackPorts`),
`internal/ui/qml/dialogs/RouteDialog.qml`; `TestTheRouteFormsDomainAndPort`, `TestSplitHost`.
