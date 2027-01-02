// Main.qml — AutoPanel's admin screen, in QML.
//
// STRUCTURE ONLY: what is on the screen, where it is docked, and what each
// control triggers. It names no colour (the imported theme does) and no text
// (the catalogs do), and runs nothing itself: every action is an App command,
// and the Go host (package ui) decides what it does through the daemon's
// client.
//
// The screen, top down: the menu bar, with the dock in its right corner; the
// widgets, tiled over the rest of the window (golib's TileManager), each read
// again every few seconds while it is shown; and the status bar. The menus
// open the panels (golib's tui.panels Panel), which float over the widgets
// until they are closed, or hidden in the dock. A list and what acts on it
// are two panes, the rows on the left and the selected row on the right, the
// buttons under both; each button carries its key in its label. No line of
// the screen lists keys: Help › Keys does.
//
// A menu row that is not built yet is declared disabled, so the menu shows
// where each part of the panel will live.

import tui 1.0
import autopanel 1.0              // App: the panel's state and commands
import autopanel.theme.dark 1.0   // the Theme singleton; System › Theme switches it
import autopanel.dialogs 1.0      // Login, RouteDialog, BrowseDialog, SiteThemeDialog, ReviewDialog, PromptDialog, SecretDialog, DnsDialog, UpdateDialog, TotpDialog, OnceDialog, AppPasswordDialog, ConfirmDialog, PlanDialog
import autopanel.views 1.0        // Keys, About
import tui.panels 1.0             // Panel: the panels the menus open (golib)
import tui.tiles 1.0              // TilePanel: the widgets of the main screen (golib)

Window {
    // below this, the screen asks to be enlarged: a terminal's classic size
    minimumWidth: 80
    minimumHeight: 24
    color: Theme.app.backdrop
    palette.window: Theme.app.window
    palette.windowText: Theme.app.windowText
    palette.button: Theme.app.button
    palette.buttonText: Theme.app.buttonText
    palette.highlight: Theme.app.highlight
    palette.accent: Theme.menu.accent    // the access keys' colour: the menu bar's, and every button's
    palette.highlightedText: Theme.app.highlightedText
    palette.base: Theme.app.base
    palette.text: Theme.app.text
    palette.inactive.highlight: Theme.app.inactive.highlight
    palette.inactive.highlightedText: Theme.app.inactive.highlightedText
    palette.mid: Theme.app.mid
    palette.light: Theme.app.light

    // the previews' colours, set once here and inherited by every highlighter
    syntax.keyword: Theme.syntax.keyword
    syntax.controlFlow: Theme.syntax.controlFlow
    syntax.dataType: Theme.syntax.dataType
    syntax.attribute: Theme.syntax.attribute
    syntax.function: Theme.syntax.function
    syntax.string: Theme.syntax.string
    syntax.specialChar: Theme.syntax.specialChar
    syntax.decVal: Theme.syntax.decVal
    syntax.float: Theme.syntax.float
    syntax.baseN: Theme.syntax.baseN
    syntax.constant: Theme.syntax.constant
    syntax.comment: Theme.syntax.comment
    syntax.alert: Theme.syntax.alert
    syntax.import: Theme.syntax.import
    syntax.operator: Theme.syntax.operator

    // ---- the Window's keys: live wherever the focused control leaves them ----
    Shortcut { sequence: "r"; onActivated: App.refresh() }
    Shortcut { sequence: "q"; onActivated: App.quit() }
    Shortcut { sequence: "Ctrl+C"; onActivated: App.quit() }
    Shortcut { sequence: "F1"; onActivated: App.openKeys() }

    // ---- the menu bar, and the dock in its corner ----
    MenuBar {
        Dock.edge: Tui.Top
        vimNavigation: true
        palette.window: Theme.menu.window
        palette.windowText: Theme.menu.windowText
        palette.highlight: Theme.menu.highlight
        palette.highlightedText: Theme.menu.highlightedText
        palette.accent: Theme.menu.accent

        Menu {
            title: qsTrId("autopanel.menu.system.title")
            MenuItem { text: qsTrId("autopanel.menu.system.metrics"); onTriggered: App.openMonitor("metrics") }
            MenuItem { text: qsTrId("autopanel.menu.system.audit"); onTriggered: App.openMonitor("audit") }
            MenuItem { text: qsTrId("autopanel.menu.system.logins"); onTriggered: App.openMonitor("logins") }
            MenuItem { text: qsTrId("autopanel.menu.system.ports"); onTriggered: App.openMonitor("ports") }
            MenuItem { text: qsTrId("autopanel.menu.system.firewall"); enabled: App.isAdmin; onTriggered: App.openFirewall() }
            MenuItem { text: qsTrId("autopanel.menu.system.checks"); onTriggered: App.openChecks() }
            MenuItem { text: qsTrId("autopanel.menu.system.api"); enabled: App.isAdmin; onTriggered: App.setAPI() }
            MenuItem { text: qsTrId("autopanel.menu.system.update"); enabled: App.isAdmin; onTriggered: App.openUpdate() }
            MenuSeparator {}
            Menu {
                title: qsTrId("autopanel.menu.system.theme")
                // golib's themes, every one it ships (theme.go: themeRows)
                Instantiator {
                    model: App.themes
                    MenuItem { text: model.label; group: "theme"; checked: model.checked; onTriggered: App.useTheme(model.key) }
                }
            }
            Menu {
                title: qsTrId("autopanel.menu.system.language")
                // each in its own script, the same in every language (language.go)
                MenuItem { text: "&1. English";            group: "language"; checked: App.language_en;    onTriggered: App.setLanguage("en") }
                MenuItem { text: "&2. 한국어";             group: "language"; checked: App.language_ko_KR; onTriggered: App.setLanguage("ko_KR") }
                MenuItem { text: "&3. 日本語";             group: "language"; checked: App.language_ja_JP; onTriggered: App.setLanguage("ja_JP") }
                MenuItem { text: "&4. 中文";               group: "language"; checked: App.language_zh_CN; onTriggered: App.setLanguage("zh_CN") }
                MenuItem { text: "&5. Español";            group: "language"; checked: App.language_es;    onTriggered: App.setLanguage("es") }
                MenuItem { text: "&6. Português (Brasil)"; group: "language"; checked: App.language_pt_BR; onTriggered: App.setLanguage("pt_BR") }
            }
            MenuSeparator {}
            MenuItem { text: qsTrId("autopanel.menu.system.refresh"); onTriggered: App.refresh() }
            MenuItem { text: qsTrId("autopanel.menu.system.quit"); onTriggered: App.quit() }
        }
        Menu {
            title: qsTrId("autopanel.menu.routes.title")
            MenuItem { text: qsTrId("autopanel.menu.routes.proxy"); onTriggered: App.openRoutes() }
            MenuItem { text: qsTrId("autopanel.menu.routes.domains"); onTriggered: App.openDomains() }
            MenuItem { text: qsTrId("autopanel.menu.routes.forwarding"); onTriggered: App.openForwards() }
            MenuItem { text: qsTrId("autopanel.menu.routes.tunnels"); onTriggered: App.openTunnels() }
        }
        Menu {
            title: qsTrId("autopanel.menu.certs.title")
            // Which Let's Encrypt service issues the certificates. A shared
            // group makes the two a radio set; the host checks the one in use.
            Menu {
                title: qsTrId("autopanel.menu.certs.type")
                MenuItem { text: qsTrId("autopanel.menu.certs.production"); group: "ca"; checked: App.caProduction; onTriggered: App.setCA("production") }
                MenuItem { text: qsTrId("autopanel.menu.certs.staging");    group: "ca"; checked: App.caStaging;    onTriggered: App.setCA("staging") }
            }
            MenuItem { text: qsTrId("autopanel.menu.certs.list"); onTriggered: App.openMonitor("certList") }
            MenuItem { text: qsTrId("autopanel.menu.certs.cloudflare"); enabled: App.isAdmin; onTriggered: App.setCloudflare() }
            MenuItem { text: qsTrId("autopanel.menu.certs.cloudflareClear"); enabled: App.cloudflareClearable; onTriggered: App.clearCloudflare() }
        }
        Menu {
            title: qsTrId("autopanel.menu.services.title")
            MenuItem { text: qsTrId("autopanel.menu.services.stacks"); onTriggered: App.openStacks() }
            MenuItem { text: qsTrId("autopanel.menu.services.add"); enabled: App.canChange; onTriggered: App.addStack() }
        }
        Menu {
            title: qsTrId("autopanel.menu.mail.title")
            MenuItem { text: qsTrId("autopanel.menu.mail.setup"); enabled: App.mailNotSetUp; onTriggered: App.mailSetup() }
            MenuItem { text: qsTrId("autopanel.menu.mail.domains"); onTriggered: App.openMailDomains() }
            MenuItem { text: qsTrId("autopanel.menu.mail.accounts"); onTriggered: App.openMailAccounts() }
            MenuItem { text: qsTrId("autopanel.menu.mail.server"); onTriggered: App.openMailServer() }
            MenuItem { text: qsTrId("autopanel.menu.mail.dns"); onTriggered: App.openDnsRecords() }
        }
        Menu {
            title: qsTrId("autopanel.menu.sites.title")
            MenuItem { text: qsTrId("autopanel.menu.sites.sites"); enabled: App.isAdmin; onTriggered: App.openSites() }
            MenuItem { text: qsTrId("autopanel.menu.sites.documents"); onTriggered: App.openSiteDocs() }
            MenuItem { text: qsTrId("autopanel.menu.sites.themes"); enabled: App.isAdmin; onTriggered: App.openSiteThemes() }
        }
        Menu {
            title: qsTrId("autopanel.menu.users.title")
            MenuItem { text: qsTrId("autopanel.menu.users.manage"); enabled: App.isAdmin; onTriggered: App.openUsers() }
            MenuSeparator {}
            MenuItem { text: qsTrId("autopanel.menu.users.passphrase"); onTriggered: App.changePassphrase() }
            MenuItem { text: qsTrId("autopanel.menu.users.totp"); onTriggered: App.openTwoFactor() }
            MenuItem { text: qsTrId("autopanel.menu.users.totpHost"); enabled: App.canChange; onTriggered: App.openTwoFactorHost() }
            MenuItem { text: qsTrId("autopanel.menu.users.tokens"); onTriggered: App.openTokens() }
            MenuItem { text: qsTrId("autopanel.menu.users.drives"); enabled: App.isAdmin; onTriggered: App.openDrives() }
        }
        Menu {
            title: qsTrId("autopanel.menu.go.title")
            // checked while the panel is open; its shells run on while it is hidden
            MenuItem { text: qsTrId("autopanel.menu.go.terminal"); checkable: true; checked: App.terminalShown; onTriggered: App.toggleTerminal() }
        }
        // the screen's parts: the status bar, each widget, and their layout
        Menu {
            title: qsTrId("autopanel.menu.view.title")
            MenuItem { text: qsTrId("autopanel.menu.view.statusBar"); checkable: true; checked: App.statusShown; onTriggered: App.toggleStatusBar() }
            MenuSeparator {}
            MenuItem { text: qsTrId("autopanel.menu.view.host"); checkable: true; checked: App.hostShown; onTriggered: App.toggleWidget("hostWidget") }
            MenuItem { text: qsTrId("autopanel.menu.view.network"); checkable: true; checked: App.networkShown; onTriggered: App.toggleWidget("networkWidget") }
            MenuItem { text: qsTrId("autopanel.menu.view.stacks"); checkable: true; checked: App.stacksWidgetShown; onTriggered: App.toggleWidget("stacksWidget") }
            MenuItem { text: qsTrId("autopanel.menu.view.traffic"); checkable: true; checked: App.trafficShown; onTriggered: App.toggleWidget("trafficWidget") }
            MenuItem { text: qsTrId("autopanel.menu.view.certs"); checkable: true; checked: App.certsShown; onTriggered: App.toggleWidget("certsWidget") }
            MenuItem { text: qsTrId("autopanel.menu.view.ports"); checkable: true; checked: App.portsShown; onTriggered: App.toggleWidget("portsWidget") }
            MenuItem { text: qsTrId("autopanel.menu.view.activity"); checkable: true; checked: App.activityShown; onTriggered: App.toggleWidget("activityWidget") }
            MenuItem { text: qsTrId("autopanel.menu.view.mail"); checkable: true; checked: App.mailWidgetShown; onTriggered: App.toggleWidget("mailWidget") }
            MenuItem { text: qsTrId("autopanel.menu.view.news"); checkable: true; checked: App.newsShown; onTriggered: App.toggleWidget("newsWidget") }
            MenuSeparator {}
            MenuItem { text: qsTrId("autopanel.menu.view.reset"); onTriggered: App.resetLayout() }
        }
        Menu {
            title: qsTrId("autopanel.menu.help.title")
            MenuItem { text: qsTrId("autopanel.menu.help.keys"); onTriggered: App.openKeys() }
            MenuItem { text: qsTrId("autopanel.menu.help.about"); onTriggered: aboutDialog.open() }
        }
        // the dock, the bar's corner: one icon per widget, then one per open
        // panel; a click shows or hides it (dock.go). A hidden one's icon is
        // dimmed. color, golib's: a Button wears no palette role
        Flex {
            direction: Tui.Horizontal
            Repeater {
                model: App.dock
                Button { text: model.icon; flat: true; toolTipText: model.title; onClicked: App.goDock(model.key)
                         color: model.hidden ? Theme.document.lineNumber : Theme.menu.windowText }
            }
        }
    }

    // ---- the widgets: the main screen, three rows of one height, each with a
    // tile manager of its own, so that its tiles are of one width. No tile is
    // at a centre: a manager's centre tile cannot be hidden. The last one shown
    // in a row fills it, and a row with none shown is hidden (dock.go). Reset the
    // layout takes what is between the two marks out, and puts it back.
    // Alt-right drag moves a shared border, Alt-left drag moves a tile in its
    // row; its place is kept for the session (dock.go). ----
    // <widgets>
    TileManager {
        Tile {
            id: rowOne
            edge: Tui.Top; size: App.rowOneSize; minimizable: true
            TileManager {
                // the host: four gauges and two lines (widgets.go: hostGauges)
                TilePanel {
                    id: hostWidget
                    heading: qsTrId("autopanel.title.widget.host")
                    edge: App.hostEdge; size: App.hostSize
                    edges: "left right"
                    minimumWidth: 30; minimumHeight: 5
                    onChanged: App.widgetChanged()
                    onDocked: App.widgetDocked("hostWidget", edge)
                    onResized: App.widgetResized("hostWidget", size)
                    Flex {
                        direction: Tui.Vertical
                        Text { text: App.hostError; visible: App.hostErrorShown; color: Theme.syntax.alert }
                        Flex {
                            direction: Tui.Horizontal
                            Text { text: qsTrId("autopanel.label.host.cpu"); Layout.preferredWidth: 9 }
                            Text { text: App.hostCpuBar; color: App.hostCpuHot ? Theme.syntax.alert : Theme.syntax.string }
                            Text { text: " " }
                            Text { text: App.hostCpuValue; Layout.fillWidth: true }
                        }
                        Flex {
                            direction: Tui.Horizontal
                            Text { text: qsTrId("autopanel.label.host.memory"); Layout.preferredWidth: 9 }
                            Text { text: App.hostMemoryBar; color: App.hostMemoryHot ? Theme.syntax.alert : Theme.syntax.string }
                            Text { text: " " }
                            Text { text: App.hostMemoryValue; Layout.fillWidth: true }
                        }
                        Flex {
                            direction: Tui.Horizontal
                            Text { text: qsTrId("autopanel.label.host.swap"); Layout.preferredWidth: 9 }
                            Text { text: App.hostSwapBar; color: App.hostSwapHot ? Theme.syntax.alert : Theme.syntax.string }
                            Text { text: " " }
                            Text { text: App.hostSwapValue; Layout.fillWidth: true }
                        }
                        Flex {
                            direction: Tui.Horizontal
                            Text { text: qsTrId("autopanel.label.host.disk"); Layout.preferredWidth: 9 }
                            Text { text: App.hostDiskBar; color: App.hostDiskHot ? Theme.syntax.alert : Theme.syntax.string }
                            Text { text: " " }
                            Text { text: App.hostDiskValue; Layout.fillWidth: true }
                        }
                        Flex {
                            direction: Tui.Horizontal
                            Text { text: qsTrId("autopanel.label.host.load"); Layout.preferredWidth: 9 }
                            Text { text: App.hostLoad; Layout.fillWidth: true }
                        }
                        Flex {
                            direction: Tui.Horizontal
                            Text { text: qsTrId("autopanel.label.host.uptime"); Layout.preferredWidth: 9 }
                            Text { text: App.hostUptime; Layout.fillWidth: true }
                        }
                    }
                }

                // each container: state, health and memory; Enter opens the stacks panel on it
                TilePanel {
                    id: stacksWidget
                    heading: qsTrId("autopanel.title.widget.stacks")
                    edge: App.stacksWidgetEdge; size: App.stacksWidgetSize
                    edges: "left right"
                    minimumWidth: 30; minimumHeight: 5
                    onChanged: App.widgetChanged()
                    onDocked: App.widgetDocked("stacksWidget", edge)
                    onResized: App.widgetResized("stacksWidget", size)
                    Flex {
                        direction: Tui.Vertical
                        Text { text: App.stacksWidgetError; visible: App.stacksWidgetErrorShown; color: Theme.syntax.alert }
                        TableView {
                            id: stackSummaryTable
                            focus: true
                            Layout.fillHeight: true
                            palette.highlight: Theme.document.highlight
                            palette.highlightedText: Theme.document.highlightedText
                            model: App.stackSummary
                            onActivated: App.openStackAt(index)
                            TableViewColumn { role: "name"; title: "CONTAINER"; width: 12 }
                            TableViewColumn { role: "state"; title: "STATE"; width: 16 }
                            TableViewColumn { role: "health"; title: "HEALTH"; width: 8 }
                            TableViewColumn { role: "memory"; title: "MEMORY" }
                        }
                    }
                }

                // the certificate service in use, and the hosts it issues for: the
                // centre, the room the other tiles leave
                TilePanel {
                    id: certsWidget
                    heading: qsTrId("autopanel.title.widget.certs")
                    edge: App.certsEdge; size: App.certsSize
                    edges: "left right"
                    minimumWidth: 24; minimumHeight: 4
                    onChanged: App.widgetChanged()
                    onDocked: App.widgetDocked("certsWidget", edge)
                    onResized: App.widgetResized("certsWidget", size)
                    Flex {
                        direction: Tui.Vertical
                        Text { text: App.certsError; visible: App.certsErrorShown; color: Theme.syntax.alert }
                        Text { text: App.certIssuer; wrapMode: Tui.WordWrap }
                        Text { text: App.certChallenge }
                        TableView {
                            id: certsTable
                            Layout.fillHeight: true
                            palette.highlight: Theme.document.highlight
                            palette.highlightedText: Theme.document.highlightedText
                            model: App.certHosts
                            onActivated: App.openRoutes()
                            TableViewColumn { role: "host"; title: "HOST"; width: 16 }
                            TableViewColumn { role: "domain"; title: "DOMAIN"; width: 0 }
                        }
                    }
                }
            }
        }

        Tile {
            id: rowTwo
            edge: Tui.Top; size: App.rowTwoSize; minimizable: true
            TileManager {
                // each interface: the rates since the last read, and the totals
                TilePanel {
                    id: networkWidget
                    heading: qsTrId("autopanel.title.widget.network")
                    edge: App.networkEdge; size: App.networkSize
                    edges: "left right"
                    minimumWidth: 30; minimumHeight: 4
                    onChanged: App.widgetChanged()
                    onDocked: App.widgetDocked("networkWidget", edge)
                    onResized: App.widgetResized("networkWidget", size)
                    Flex {
                        direction: Tui.Vertical
                        Text { text: App.networkError; visible: App.networkErrorShown; color: Theme.syntax.alert }
                        TableView {
                            id: networkTable
                            Layout.fillHeight: true
                            palette.highlight: Theme.document.highlight
                            palette.highlightedText: Theme.document.highlightedText
                            model: App.network
                            TableViewColumn { role: "name"; title: "INTERFACE"; width: 10 }
                            TableViewColumn { role: "rx"; title: "IN/S"; width: 9 }
                            TableViewColumn { role: "tx"; title: "OUT/S"; width: 9 }
                            TableViewColumn { role: "rxTotal"; title: "IN"; width: 9 }
                            TableViewColumn { role: "txTotal"; title: "OUT"; width: 9 }
                            TableViewColumn { role: "errors"; title: "ERRORS" }
                        }
                    }
                }

                // the gate's requests since it started, and each domain with its routes:
                // the requests are not counted by domain
                TilePanel {
                    id: trafficWidget
                    heading: qsTrId("autopanel.title.widget.traffic")
                    edge: App.trafficEdge; size: App.trafficSize
                    edges: "left right"
                    minimumWidth: 24; minimumHeight: 4
                    onChanged: App.widgetChanged()
                    onDocked: App.widgetDocked("trafficWidget", edge)
                    onResized: App.widgetResized("trafficWidget", size)
                    Flex {
                        direction: Tui.Vertical
                        Text { text: App.trafficError; visible: App.trafficErrorShown; color: Theme.syntax.alert }
                        Text { text: App.trafficRequests; wrapMode: Tui.WordWrap }
                        TableView {
                            id: trafficTable
                            Layout.fillHeight: true
                            palette.highlight: Theme.document.highlight
                            palette.highlightedText: Theme.document.highlightedText
                            model: App.trafficDomains
                            onActivated: App.openDomains()
                            TableViewColumn { role: "name"; title: "DOMAIN"; width: 0 }
                            TableViewColumn { role: "routes"; title: "ROUTES"; width: 7 }
                        }
                    }
                }

                // the listening sockets, short: the System menu's panel has them whole.
                // Declared after the centre: a strip takes its depth in this order
                TilePanel {
                    id: portsWidget
                    heading: qsTrId("autopanel.title.widget.ports")
                    edge: App.portsEdge; size: App.portsSize
                    edges: "left right"
                    minimumWidth: 24; minimumHeight: 4
                    onChanged: App.widgetChanged()
                    onDocked: App.widgetDocked("portsWidget", edge)
                    onResized: App.widgetResized("portsWidget", size)
                    Flex {
                        direction: Tui.Vertical
                        Text { text: App.portsError; visible: App.portsErrorShown; color: Theme.syntax.alert }
                        TableView {
                            id: portSummaryTable
                            Layout.fillHeight: true
                            palette.highlight: Theme.document.highlight
                            palette.highlightedText: Theme.document.highlightedText
                            model: App.portSummary
                            onActivated: App.openMonitor("ports")
                            TableViewColumn { role: "proto"; title: "PROTO"; width: 6 }
                            TableViewColumn { role: "port"; title: "PORT"; width: 6 }
                            TableViewColumn { role: "process"; title: "PROCESS"; width: 12 }
                            TableViewColumn { role: "use"; title: "FOR" }
                        }
                    }
                }
            }
        }

        Tile {
            id: rowThree
            edge: Tui.Top; size: App.rowThreeSize; minimizable: true
            TileManager {
                // the newest audit entries
                TilePanel {
                    id: activityWidget
                    heading: qsTrId("autopanel.title.widget.activity")
                    edge: App.activityEdge; size: App.activitySize
                    edges: "left right"
                    minimumWidth: 30; minimumHeight: 4
                    onChanged: App.widgetChanged()
                    onDocked: App.widgetDocked("activityWidget", edge)
                    onResized: App.widgetResized("activityWidget", size)
                    Flex {
                        direction: Tui.Vertical
                        Text { text: App.activityError; visible: App.activityErrorShown; color: Theme.syntax.alert }
                        TableView {
                            id: activityTable
                            Layout.fillHeight: true
                            palette.highlight: Theme.document.highlight
                            palette.highlightedText: Theme.document.highlightedText
                            model: App.activity
                            onActivated: App.openMonitor("audit")
                            TableViewColumn { role: "time"; title: "TIME"; width: 12 }
                            TableViewColumn { role: "actor"; title: "WHO"; width: 20 }
                            TableViewColumn { role: "action"; title: "ACTION"; width: 18 }
                            TableViewColumn { role: "subject"; title: "SUBJECT" }
                        }
                    }
                }

                // mail: whether it is ready, what waits to leave and how much of it is
                // failing, the records not ok; the failing messages, oldest first.
                // Enter opens Mail › Server
                TilePanel {
                    id: mailWidget
                    heading: qsTrId("autopanel.title.widget.mail")
                    edge: App.mailWidgetEdge; size: App.mailWidgetSize
                    edges: "left right"
                    minimumWidth: 28; minimumHeight: 6
                    onChanged: App.widgetChanged()
                    onDocked: App.widgetDocked("mailWidget", edge)
                    onResized: App.widgetResized("mailWidget", size)
                    Flex {
                        direction: Tui.Vertical
                        Text { text: App.mailWidgetError; visible: App.mailWidgetErrorShown; color: Theme.syntax.alert }
                        Text { text: App.mailWidgetState }
                        Text { text: App.mailWidgetWaiting }
                        Text { text: App.mailWidgetOldest }
                        Text { text: App.mailWidgetRecords }
                        TableView {
                            id: mailQueueTable
                            Layout.fillHeight: true
                            palette.highlight: Theme.document.highlight
                            palette.highlightedText: Theme.document.highlightedText
                            model: App.mailWidgetQueue
                            onCurrentIndexChanged: App.mailQueueMoved(index)
                            onActivated: App.openMailServer()
                            TableViewColumn { role: "from"; title: "FROM"; width: 0 }
                            TableViewColumn { role: "to"; title: "TO"; width: 0 }
                            TableViewColumn { role: "tries"; title: "TRIES"; width: 5 }
                        }
                    }
                }

                // the newsletter: what the project says about AutoPanel. Samples
                // compiled into the panel until the core has read a release's notice.
                TilePanel {
                    id: newsWidget
                    heading: qsTrId("autopanel.title.widget.news")
                    edge: App.newsEdge; size: App.newsSize
                    edges: "left right"
                    minimumWidth: 30; minimumHeight: 5
                    onChanged: App.widgetChanged()
                    onDocked: App.widgetDocked("newsWidget", edge)
                    onResized: App.widgetResized("newsWidget", size)
                    Flex {
                        direction: Tui.Vertical
                        Text { text: App.newsNote; color: Theme.syntax.comment; wrapMode: Tui.WordWrap }
                        Text { text: " " }
                        Text { text: App.newsText; wrapMode: Tui.WordWrap; Layout.fillHeight: true }
                    }
                }
            }
        }
    }
    // </widgets>

    // ---- the status bar: the running AutoPanel on the left, when it was
    // read in the centre, what the last action did on the right. View ›
    // Status bar hides it ----
    StatusBar {
        Dock.edge: Tui.Bottom
        visible: App.statusShown
        palette.window: Theme.status.window
        palette.windowText: Theme.status.windowText
        left: App.status
        center: App.statusCenter
        right: App.message
    }

    // ---- the panels: each a Panel (golib's), opened from its menu row in the
    // middle of the screen, until it is closed (q, Esc, Close) or hidden in
    // the dock. A panel's keys are live while the keyboard is in it, and each
    // is a button's access key. None is h, j, k or l: a list moves by them ----

    // Services › Stacks: each stack and its containers on the left, the
    // selected one on the right; a button acts on that row (services.go)
    Panel {
        id: stacksPanel
        key: "stacks"
        heading: qsTrId("autopanel.title.panel.stacks")
        edge: Tui.Center; size: 90; length: 90
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("stacks")
        onClosed: App.panelClosed("stacks")
        onChanged: App.panelChanged("stacks", operation)
        Shortcut { sequence: "a"; onActivated: App.addStack() }
        Shortcut { sequence: "p"; onActivated: App.applyStack(stacksTable.currentIndex) }
        Shortcut { sequence: "t"; onActivated: App.startService(stacksTable.currentIndex) }
        Shortcut { sequence: "x"; onActivated: App.stopService(stacksTable.currentIndex) }
        Shortcut { sequence: "e"; onActivated: App.restartService(stacksTable.currentIndex) }
        Shortcut { sequence: "o"; onActivated: App.logsOf(stacksTable.currentIndex) }
        Shortcut { sequence: "u"; onActivated: App.pullStack(stacksTable.currentIndex) }
        Shortcut { sequence: "s"; onActivated: App.updateFromSource(stacksTable.currentIndex) }
        Shortcut { sequence: "i"; onActivated: App.registryOf(stacksTable.currentIndex) }
        Shortcut { sequence: "r"; onActivated: App.removeStack(stacksTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.6
                Frame {
                    title: App.stacksTitle
                    TableView {
                        id: stacksTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.stacks
                        currentIndex: App.stacksAt
                        onCurrentIndexChanged: App.stackMoved(index)
                        onActivated: App.applyStack(index)
                        TableViewColumn { role: "name"; title: "STACK"; width: 14 }
                        TableViewColumn { role: "state"; title: "STATE"; width: 0 }
                        TableViewColumn { role: "health"; title: "HEALTH"; width: 8 }
                        TableViewColumn { role: "deploy"; title: "LAST DEPLOY"; width: 12 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.stackDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flow {
                spacing: 1
                rowSpacing: 0
                Button { text: qsTrId("autopanel.button.stacks.add"); toolTipText: App.tipStacksAdd; onClicked: App.addStack() }
                Button { text: qsTrId("autopanel.button.stacks.apply"); toolTipText: App.tipStacksApply; onClicked: App.applyStack(stacksTable.currentIndex) }
                Button { text: qsTrId("autopanel.button.stacks.start"); toolTipText: App.tipStacksStart; onClicked: App.startService(stacksTable.currentIndex) }
                Button { text: qsTrId("autopanel.button.stacks.stop"); toolTipText: App.tipStacksStop; onClicked: App.stopService(stacksTable.currentIndex) }
                Button { text: qsTrId("autopanel.button.stacks.restart"); toolTipText: App.tipStacksRestart; onClicked: App.restartService(stacksTable.currentIndex) }
                Button { text: qsTrId("autopanel.button.stacks.logs"); toolTipText: App.tipStacksLogs; onClicked: App.logsOf(stacksTable.currentIndex) }
                Button { text: qsTrId("autopanel.button.stacks.pull"); toolTipText: App.tipStacksPull; onClicked: App.pullStack(stacksTable.currentIndex) }
                Button { text: qsTrId("autopanel.button.stacks.update"); toolTipText: App.tipStacksUpdate; enabled: App.stackCanUpdate; onClicked: App.updateFromSource(stacksTable.currentIndex) }
                Button { text: qsTrId("autopanel.button.stacks.registry"); toolTipText: App.tipStacksRegistry; onClicked: App.registryOf(stacksTable.currentIndex) }
                Button { text: qsTrId("autopanel.button.stacks.remove"); toolTipText: App.tipStacksRemove; onClicked: App.removeStack(stacksTable.currentIndex) }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("stacks") }
            }
        }
    }

    // a stack's journal, or one container's, oldest first
    Panel {
        id: stackLogsPanel
        key: "stackLogs"
        heading: qsTrId("autopanel.title.panel.stackLog")
        edge: Tui.Center; size: 85; length: 90
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("stackLogs")
        onClosed: App.panelClosed("stackLogs")
        onChanged: App.panelChanged("stackLogs", operation)
        Shortcut { sequence: "r"; onActivated: App.reloadLogs() }
        Flex {
            direction: Tui.Vertical
            Frame {
                Layout.fillHeight: true
                title: App.stackLogsTitle
                TableView {
                    id: stackLogsTable
                    palette.highlight: Theme.document.highlight
                    palette.highlightedText: Theme.document.highlightedText
                    model: App.stackLogs
                    TableViewColumn { role: "line"; title: "JOURNAL" }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.panel.reload"); toolTipText: App.tipLogsReload; onClicked: App.reloadLogs() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("stackLogs") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Routes › Proxy routes: the routes on the left, the selected one and its
    // domain on the right (routes.go)
    Panel {
        id: routesPanel
        key: "routes"
        heading: qsTrId("autopanel.title.panel.routes")
        edge: Tui.Center; size: 85; length: 85
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("routes")
        onClosed: App.panelClosed("routes")
        onChanged: App.panelChanged("routes", operation)
        Shortcut { sequence: "a"; onActivated: App.add() }
        Shortcut { sequence: "e"; onActivated: App.edit(routesTable.currentIndex) }
        Shortcut { sequence: "r"; onActivated: App.remove(routesTable.currentIndex) }
        Shortcut { sequence: "m"; onActivated: App.openDomains() }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.5
                Frame {
                    title: App.routesTitle
                    TableView {
                        id: routesTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.routes
                        onCurrentIndexChanged: App.routeMoved(index)
                        onActivated: App.edit(index)
                        TableViewColumn { role: "id"; title: "ID"; width: 5 }
                        TableViewColumn { role: "host"; title: "HOST"; width: 0 }
                        TableViewColumn { role: "path"; title: "PATH"; width: 10 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.routeDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.routes.add"); toolTipText: App.tipRoutesAdd; onClicked: App.add() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.routes.edit"); toolTipText: App.tipRoutesEdit; onClicked: App.edit(routesTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.routes.remove"); toolTipText: App.tipRoutesRemove; onClicked: App.remove(routesTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.routes.domains"); toolTipText: App.tipRoutesDomains; onClicked: App.openDomains() }
                Text { text: " " }
                Button { id: routesClose; text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("routes") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Users › Users: the panel's users on the left, the selected one on the
    // right (account.go). Admins only; the daemon refuses anyone else.
    Panel {
        id: usersPanel
        key: "users"
        heading: qsTrId("autopanel.title.panel.users")
        edge: Tui.Center; size: 90; length: 75
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("users")
        onClosed: App.panelClosed("users")
        onChanged: App.panelChanged("users", operation)
        Shortcut { sequence: "a"; onActivated: App.userAdd() }
        Shortcut { sequence: "o"; onActivated: App.userRole(usersTable.currentIndex) }
        Shortcut { sequence: "e"; onActivated: App.userReset(usersTable.currentIndex) }
        Shortcut { sequence: "d"; onActivated: App.userDisable(usersTable.currentIndex) }
        Shortcut { sequence: "u"; onActivated: App.userUnlock(usersTable.currentIndex) }
        Shortcut { sequence: "r"; onActivated: App.userRemove(usersTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.55
                Frame {
                    title: App.usersTitle
                    TableView {
                        id: usersTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.users
                        onCurrentIndexChanged: App.userMoved(index)
                        TableViewColumn { role: "name"; title: "USER"; width: 0 }
                        TableViewColumn { role: "role"; title: "ROLE"; width: 9 }
                        TableViewColumn { role: "factor"; title: "2FA"; width: 4 }
                        TableViewColumn { role: "state"; title: "STATE"; width: 14 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.userDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.users.add"); toolTipText: App.tipUsersAdd; onClicked: App.userAdd() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.users.role"); toolTipText: App.tipUsersRole; onClicked: App.userRole(usersTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.users.reset"); toolTipText: App.tipUsersReset; onClicked: App.userReset(usersTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.users.disable"); toolTipText: App.tipUsersDisable; onClicked: App.userDisable(usersTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.users.unlock"); toolTipText: App.tipUsersUnlock; onClicked: App.userUnlock(usersTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.users.remove"); toolTipText: App.tipUsersRemove; onClicked: App.userRemove(usersTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("users") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Users › Drives: the members' drives on the left; the selected one, and the
    // drive itself, on the right (drives.go)
    Panel {
        id: drivesPanel
        key: "drives"
        heading: qsTrId("autopanel.title.panel.drives")
        edge: Tui.Center; size: 75; length: 80
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("drives")
        onClosed: App.panelClosed("drives")
        onChanged: App.panelChanged("drives", operation)
        Shortcut { sequence: "u"; onActivated: App.setDriveQuota(drivesTable.currentIndex) }
        Shortcut { sequence: "v"; onActivated: App.openDriveDevices(drivesTable.currentIndex) }
        Shortcut { sequence: "r"; onActivated: App.removeDrive(drivesTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.5
                Frame {
                    title: App.drivesTitle
                    TableView {
                        id: drivesTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.drives
                        onCurrentIndexChanged: App.driveMoved(index)
                        TableViewColumn { role: "member"; title: "MEMBER"; width: 0 }
                        TableViewColumn { role: "used"; title: "USED"; width: 11 }
                        TableViewColumn { role: "quota"; title: "QUOTA"; width: 11 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.driveDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.drives.quota"); toolTipText: App.tipDrivesQuota; onClicked: App.setDriveQuota(drivesTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.drives.devices"); toolTipText: App.tipDrivesDevices; onClicked: App.openDriveDevices(drivesTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.drives.remove"); toolTipText: App.tipDrivesRemove; onClicked: App.removeDrive(drivesTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("drives") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Users › API tokens: one's own tokens (an admin's: everyone's)
    Panel {
        id: tokensPanel
        key: "tokens"
        heading: qsTrId("autopanel.title.panel.tokens")
        edge: Tui.Center; size: 80; length: 70
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("tokens")
        onClosed: App.panelClosed("tokens")
        onChanged: App.panelChanged("tokens", operation)
        Shortcut { sequence: "n"; onActivated: App.tokenCreate() }
        Shortcut { sequence: "r"; onActivated: App.tokenRevoke(tokensTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.6
                Frame {
                    title: App.tokensTitle
                    TableView {
                        id: tokensTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.tokens
                        onCurrentIndexChanged: App.tokenMoved(index)
                        TableViewColumn { role: "id"; title: "ID"; width: 4 }
                        TableViewColumn { role: "name"; title: "NAME"; width: 0 }
                        TableViewColumn { role: "role"; title: "ROLE"; width: 9 }
                        TableViewColumn { role: "expires"; title: "EXPIRES"; width: 11 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.tokenDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.tokens.new"); toolTipText: App.tipTokensNew; onClicked: App.tokenCreate() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.tokens.revoke"); toolTipText: App.tipTokensRevoke; onClicked: App.tokenRevoke(tokensTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("tokens") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Mail › Domains: the domains that receive mail on the left; the selected
    // one's records, each with its state, and its DKIM keys on the right (mail.go)
    Panel {
        id: mailDomainsPanel
        key: "mailDomains"
        heading: qsTrId("autopanel.title.panel.mailDomains")
        edge: Tui.Center; size: 90; length: 85
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("mailDomains")
        onClosed: App.panelClosed("mailDomains")
        onChanged: App.panelChanged("mailDomains", operation)
        Shortcut { sequence: "a"; onActivated: App.mailAddDomain() }
        Shortcut { sequence: "r"; onActivated: App.mailRemoveDomain(mailDomainsTable.currentIndex) }
        Shortcut { sequence: "t"; onActivated: App.mailTakeover(mailRecordsTable.currentIndex) }
        Shortcut { sequence: "s"; onActivated: App.mailSync() }
        Shortcut { sequence: "n"; onActivated: App.openDnsRecords() }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.32
                Frame {
                    title: App.mailDomainsTitle
                    TableView {
                        id: mailDomainsTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.mailDomains
                        onCurrentIndexChanged: App.mailDomainMoved(index)
                        TableViewColumn { role: "name"; title: "DOMAIN"; width: 0 }
                    }
                }
                Split {
                    orientation: Tui.Vertical
                    ratio: 0.55
                    Frame {
                        title: App.mailRecordsTitle
                        TableView {
                            id: mailRecordsTable
                            palette.highlight: Theme.document.highlight
                            palette.highlightedText: Theme.document.highlightedText
                            model: App.mailRecords
                            onCurrentIndexChanged: App.mailRecordMoved(index)
                            TableViewColumn { role: "state"; title: "STATE"; width: 11 }
                            TableViewColumn { role: "type"; title: "TYPE"; width: 5 }
                            TableViewColumn { role: "name"; title: "NAME"; width: 0 }
                        }
                    }
                    Frame {
                        title: qsTrId("autopanel.title.pane.details")
                        Text { text: App.mailRecordDetail; wrapMode: Tui.WordWrap }
                    }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.mail.add"); toolTipText: App.tipMailDomainAdd; onClicked: App.mailAddDomain() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.remove"); toolTipText: App.tipMailDomainRemove; onClicked: App.mailRemoveDomain(mailDomainsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.takeover"); toolTipText: App.tipMailTakeover; onClicked: App.mailTakeover(mailRecordsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.sync"); toolTipText: App.tipMailSync; onClicked: App.mailSync() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.dns"); toolTipText: App.tipMailDns; onClicked: App.openDnsRecords() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("mailDomains") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Mail › Accounts: the accounts on the left; the selected one on the
    // right, above its app passwords (a device each)
    Panel {
        id: mailAccountsPanel
        key: "mailAccounts"
        heading: qsTrId("autopanel.title.panel.mailAccounts")
        edge: Tui.Center; size: 80; length: 80
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("mailAccounts")
        onClosed: App.panelClosed("mailAccounts")
        onChanged: App.panelChanged("mailAccounts", operation)
        Shortcut { sequence: "a"; onActivated: App.mailAddAccount() }
        Shortcut { sequence: "n"; onActivated: App.mailAddAppPassword(mailAccountsTable.currentIndex) }
        Shortcut { sequence: "v"; onActivated: App.mailRevokeAppPassword(mailAppPasswordsTable.currentIndex) }
        Shortcut { sequence: "o"; onActivated: App.mailLockAccount(mailAccountsTable.currentIndex) }
        Shortcut { sequence: "r"; onActivated: App.mailRemoveAccount(mailAccountsTable.currentIndex) }
        Shortcut { sequence: "d"; onActivated: App.mailToggleAccount(mailAccountsTable.currentIndex) }
        Shortcut { sequence: "i"; onActivated: App.mailAccountAliases(mailAccountsTable.currentIndex) }
        Shortcut { sequence: "w"; onActivated: App.mailAccountForward(mailAccountsTable.currentIndex) }
        Shortcut { sequence: "c"; onActivated: App.mailForwardKeep(mailAccountsTable.currentIndex) }
        Shortcut { sequence: "u"; onActivated: App.mailAccountUser(mailAccountsTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.5
                Frame {
                    title: App.mailAccountsTitle
                    TableView {
                        id: mailAccountsTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.mailAccounts
                        onCurrentIndexChanged: App.mailAccountMoved(index)
                        TableViewColumn { role: "address"; title: "ADDRESS"; width: 0 }
                        TableViewColumn { role: "used"; title: "USED"; width: 10 }
                        TableViewColumn { role: "quota"; title: "QUOTA"; width: 10 }
                        TableViewColumn { role: "state"; title: "STATE"; width: 9 }
                    }
                }
                Split {
                    orientation: Tui.Vertical
                    ratio: 0.5 // six facts, two of which may wrap
                    Frame {
                        title: qsTrId("autopanel.title.pane.details")
                        Text { text: App.mailAccountDetail; wrapMode: Tui.WordWrap }
                    }
                    Frame {
                        title: App.mailAppPasswordsTitle
                        TableView {
                            id: mailAppPasswordsTable
                            palette.highlight: Theme.document.highlight
                            palette.highlightedText: Theme.document.highlightedText
                            model: App.mailAppPasswords
                            onCurrentIndexChanged: App.mailAppPasswordMoved(index)
                            TableViewColumn { role: "device"; title: "DEVICE"; width: 0 }
                            TableViewColumn { role: "made"; title: "MADE"; width: 11 }
                            TableViewColumn { role: "state"; title: "STATE"; width: 16 }
                        }
                    }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: App.mailToggleText; toolTipText: App.tipMailAccountDisable; onClicked: App.mailToggleAccount(mailAccountsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.aliases"); toolTipText: App.tipMailAccountAliases; onClicked: App.mailAccountAliases(mailAccountsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.forward"); toolTipText: App.tipMailAccountForward; onClicked: App.mailAccountForward(mailAccountsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.forwardKeep"); toolTipText: App.tipMailForwardKeep; onClicked: App.mailForwardKeep(mailAccountsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.user"); toolTipText: App.tipMailAccountUser; onClicked: App.mailAccountUser(mailAccountsTable.currentIndex) }
                Text { text: " "; Layout.fillWidth: true }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.mail.add"); toolTipText: App.tipMailAccountAdd; onClicked: App.mailAddAccount() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.appAdd"); toolTipText: App.tipMailAppAdd; onClicked: App.mailAddAppPassword(mailAccountsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.appRevoke"); toolTipText: App.tipMailAppRevoke; onClicked: App.mailRevokeAppPassword(mailAppPasswordsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.lock"); toolTipText: App.tipMailAccountLock; onClicked: App.mailLockAccount(mailAccountsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.remove"); toolTipText: App.tipMailAccountRemove; onClicked: App.mailRemoveAccount(mailAccountsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("mailAccounts") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Mail › Server: Stalwart's state, the loopback rule, the certificate,
    // the last DNS and certificate pass
    Panel {
        id: mailServerPanel
        key: "mailServer"
        heading: qsTrId("autopanel.title.panel.mailServer")
        edge: Tui.Center; size: 70; length: 60
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("mailServer")
        onClosed: App.panelClosed("mailServer")
        onChanged: App.panelChanged("mailServer", operation)
        Shortcut { sequence: "r"; onActivated: App.mailReload() }
        Shortcut { sequence: "s"; onActivated: App.mailSync() }
        Shortcut { sequence: "p"; onActivated: App.mailOpenPorts() }
        Shortcut { sequence: "a"; onActivated: App.mailRepair() }
        Shortcut { sequence: "u"; onActivated: App.mailUpdate() }
        Flex {
            direction: Tui.Vertical
            Frame {
                Layout.fillHeight: true
                title: App.mailServerTitle
                TableView {
                    id: mailServerTable
                    palette.highlight: Theme.document.highlight
                    palette.highlightedText: Theme.document.highlightedText
                    model: App.mailServerRows
                    TableViewColumn { role: "label"; title: ""; width: 16 }
                    TableViewColumn { role: "value"; title: ""; width: 0 }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.mail.reload"); toolTipText: App.tipMailReload; onClicked: App.mailReload() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.sync"); toolTipText: App.tipMailSync; onClicked: App.mailSync() }
                Text { text: " "; visible: App.mailCanOpenPorts }
                Button { text: qsTrId("autopanel.button.mail.openPorts"); toolTipText: App.tipMailOpenPorts; visible: App.mailCanOpenPorts; onClicked: App.mailOpenPorts() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.repair"); toolTipText: App.tipMailRepair; onClicked: App.mailRepair() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.mail.update"); toolTipText: App.tipMailUpdate; onClicked: App.mailUpdate() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("mailServer") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Routes › Port forwarding: the forwards on the left, the selected one on
    // the right (forwards.go)
    Panel {
        id: forwardsPanel
        key: "forwards"
        heading: qsTrId("autopanel.title.panel.forwards")
        edge: Tui.Center; size: 75; length: 80
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("forwards")
        onClosed: App.panelClosed("forwards")
        onChanged: App.panelChanged("forwards", operation)
        Shortcut { sequence: "a"; onActivated: App.addForward() }
        Shortcut { sequence: "r"; onActivated: App.removeForward(forwardsTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.55
                Frame {
                    title: App.forwardsTitle
                    TableView {
                        id: forwardsTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.forwards
                        onCurrentIndexChanged: App.forwardMoved(index)
                        TableViewColumn { role: "name"; title: "NAME"; width: 0 }
                        TableViewColumn { role: "ports"; title: "PORT"; width: 15 }
                        TableViewColumn { role: "target"; title: "TARGET"; width: 24 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.forwardDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.domains.add"); toolTipText: App.tipForwardsAdd; onClicked: App.addForward() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.domains.remove"); toolTipText: App.tipForwardsRemove; onClicked: App.removeForward(forwardsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("forwards") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Routes › Tunnels: the agents on the left, the selected one on the right
    // (tunnels.go)
    Panel {
        id: tunnelsPanel
        key: "tunnels"
        heading: qsTrId("autopanel.title.panel.tunnels")
        edge: Tui.Center; size: 75; length: 80
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("tunnels")
        onClosed: App.panelClosed("tunnels")
        onChanged: App.panelChanged("tunnels", operation)
        Shortcut { sequence: "a"; onActivated: App.addTunnel() }
        Shortcut { sequence: "r"; onActivated: App.removeTunnel(tunnelsTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.4
                Frame {
                    title: App.tunnelsTitle
                    TableView {
                        id: tunnelsTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.tunnels
                        onCurrentIndexChanged: App.tunnelMoved(index)
                        TableViewColumn { role: "name"; title: "NAME"; width: 0 }
                        TableViewColumn { role: "state"; title: "STATE"; width: 14 }
                        TableViewColumn { role: "targets"; title: "TARGETS"; width: 8 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.tunnelDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.domains.add"); toolTipText: App.tipTunnelsAdd; onClicked: App.addTunnel() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.domains.remove"); toolTipText: App.tipTunnelsRemove; onClicked: App.removeTunnel(tunnelsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("tunnels") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Sites › Sites: the sites on the left, the selected one on the right
    // (sites.go)
    Panel {
        id: sitesPanel
        key: "sites"
        heading: qsTrId("autopanel.title.panel.sites")
        edge: Tui.Center; size: 75; length: 80
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("sites")
        onClosed: App.panelClosed("sites")
        onChanged: App.panelChanged("sites", operation)
        Shortcut { sequence: "d"; onActivated: App.openSiteDocsAt(sitesTable.currentIndex) }
        Shortcut { sequence: "a"; onActivated: App.addSite() }
        Shortcut { sequence: "c"; onActivated: App.siteContentHost(sitesTable.currentIndex) }
        Shortcut { sequence: "t"; onActivated: App.siteTheme(sitesTable.currentIndex) }
        Shortcut { sequence: "r"; onActivated: App.removeSite(sitesTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.45
                Frame {
                    title: App.sitesTitle
                    TableView {
                        id: sitesTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.sites
                        onCurrentIndexChanged: App.siteMoved(index)
                        onActivated: App.openSiteDocsAt(index)
                        TableViewColumn { role: "host"; title: "HOST"; width: 0 }
                        TableViewColumn { role: "documents"; title: "DOCS"; width: 6 }
                        TableViewColumn { role: "state"; title: "STATE"; width: 14 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.siteDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.sites.documents"); toolTipText: App.tipSitesDocuments; onClicked: App.openSiteDocsAt(sitesTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.sites.add"); toolTipText: App.tipSitesAdd; onClicked: App.addSite() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.sites.content"); toolTipText: App.tipSitesContent; onClicked: App.siteContentHost(sitesTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.sites.theme"); toolTipText: App.tipSitesTheme; onClicked: App.siteTheme(sitesTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.sites.remove"); toolTipText: App.tipSitesRemove; onClicked: App.removeSite(sitesTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("sites") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Sites › Themes: the owner's themes this host keeps on the left, the
    // selected one on the right, with the sites that use it (themes.go)
    Panel {
        id: siteThemesPanel
        key: "siteThemes"
        heading: qsTrId("autopanel.title.panel.themes")
        edge: Tui.Center; size: 70; length: 75
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("siteThemes")
        onClosed: App.panelClosed("siteThemes")
        onChanged: App.panelChanged("siteThemes", operation)
        Shortcut { sequence: "a"; onActivated: App.addSiteTheme() }
        Shortcut { sequence: "r"; onActivated: App.removeSiteTheme(siteThemesTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.5
                Frame {
                    title: App.siteThemesTitle
                    TableView {
                        id: siteThemesTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.siteThemes
                        onCurrentIndexChanged: App.siteThemeMoved(index)
                        TableViewColumn { role: "name"; title: "NAME"; width: 0 }
                        TableViewColumn { role: "files"; title: "FILES"; width: 6 }
                        TableViewColumn { role: "size"; title: "SIZE"; width: 10 }
                        TableViewColumn { role: "sites"; title: "SITES"; width: 6 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.siteThemeDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.themes.add"); toolTipText: App.tipThemesAdd; onClicked: App.addSiteTheme() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.themes.remove"); toolTipText: App.tipThemesRemove; onClicked: App.removeSiteTheme(siteThemesTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("siteThemes") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Sites › Documents: a site's folders and documents, a folder at a time,
    // on the left; the selected one on the right (sites.go)
    Panel {
        id: siteDocsPanel
        key: "siteDocs"
        heading: qsTrId("autopanel.title.panel.siteDocs")
        edge: Tui.Center; size: 80; length: 80
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("siteDocs")
        onClosed: App.panelClosed("siteDocs")
        onChanged: App.panelChanged("siteDocs", operation)
        Shortcut { sequence: "o"; onActivated: App.siteDocOpen(siteDocsTable.currentIndex) }
        Shortcut { sequence: "u"; onActivated: App.siteDocUp() }
        Shortcut { sequence: "Backspace"; onActivated: App.siteDocUp() }
        Shortcut { sequence: "v"; onActivated: App.siteDocLevel(siteDocsTable.currentIndex) }
        Shortcut { sequence: "s"; onActivated: App.siteDocShare(siteDocsTable.currentIndex) }
        Shortcut { sequence: "p"; onActivated: App.siteDocProtect(siteDocsTable.currentIndex) }
        Shortcut { sequence: "n"; onActivated: App.siteDocUnprotect(siteDocsTable.currentIndex) }
        Shortcut { sequence: "r"; onActivated: App.siteDocRemove(siteDocsTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.5
                Frame {
                    title: App.siteDocsTitle
                    TableView {
                        id: siteDocsTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.siteDocs
                        onCurrentIndexChanged: App.siteDocMoved(index)
                        onActivated: App.siteDocOpen(index)
                        TableViewColumn { role: "name"; title: "NAME"; width: 0 }
                        TableViewColumn { role: "level"; title: "LEVEL"; width: 10 }
                        TableViewColumn { role: "owner"; title: "OWNER"; width: 12 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.siteDocDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.docs.open"); toolTipText: App.tipDocsOpen; onClicked: App.siteDocOpen(siteDocsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.docs.up"); toolTipText: App.tipDocsUp; onClicked: App.siteDocUp() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.docs.level"); toolTipText: App.tipDocsLevel; onClicked: App.siteDocLevel(siteDocsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.docs.share"); toolTipText: App.tipDocsShare; onClicked: App.siteDocShare(siteDocsTable.currentIndex) }
                Text { text: " "; Layout.fillWidth: true }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.docs.passphrase"); toolTipText: App.tipDocsPassphrase; onClicked: App.siteDocProtect(siteDocsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.docs.unprotect"); toolTipText: App.tipDocsUnprotect; onClicked: App.siteDocUnprotect(siteDocsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.docs.remove"); toolTipText: App.tipDocsRemove; onClicked: App.siteDocRemove(siteDocsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("siteDocs") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Routes › Domains: the domains and their routes' counts on the left, the
    // selected one and the routes under it on the right (routes.go)
    Panel {
        id: domainsPanel
        key: "domains"
        heading: qsTrId("autopanel.title.panel.domains")
        edge: Tui.Center; size: 75; length: 80
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("domains")
        onClosed: App.panelClosed("domains")
        onChanged: App.panelChanged("domains", operation)
        Shortcut { sequence: "a"; onActivated: App.addDomain() }
        Shortcut { sequence: "r"; onActivated: App.removeDomain(domainsTable.currentIndex) }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.45
                Frame {
                    title: App.domainsTitle
                    TableView {
                        id: domainsTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.domains
                        onCurrentIndexChanged: App.domainMoved(index)
                        TableViewColumn { role: "name"; title: "DOMAIN"; width: 0 }
                        TableViewColumn { role: "routes"; title: "ROUTES"; width: 7 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.domainDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.domains.add"); toolTipText: App.tipDomainsAdd; onClicked: App.addDomain() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.domains.remove"); toolTipText: App.tipDomainsRemove; onClicked: App.removeDomain(domainsTable.currentIndex) }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("domains") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // System › Metrics: the core's, the gate's and the host's numbers
    Panel {
        id: metricsPanel
        key: "metrics"
        heading: qsTrId("autopanel.title.panel.metrics")
        edge: Tui.Center; size: 60; length: 70
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("metrics")
        onClosed: App.panelClosed("metrics")
        onChanged: App.panelChanged("metrics", operation)
        Shortcut { sequence: "r"; onActivated: App.reloadMonitor("metrics") }
        Shortcut { sequence: "m"; onActivated: App.openMonitor("memory") }
        Flex {
            direction: Tui.Vertical
            Frame {
                Layout.fillHeight: true
                title: App.metricsTitle
                TableView {
                    id: metricsTable
                    palette.highlight: Theme.document.highlight
                    palette.highlightedText: Theme.document.highlightedText
                    model: App.metrics
                    TableViewColumn { role: "name"; title: "ITEM"; width: 22 }
                    TableViewColumn { role: "value"; title: "VALUE" }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.panel.reload"); toolTipText: App.tipMonitorReload; onClicked: App.reloadMonitor("metrics") }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.metrics.memory"); toolTipText: App.tipMetricsMemory; onClicked: App.openMonitor("memory") }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("metrics") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Certs › Certificates: each name AutoPanel serves on the left, with its
    // certificate's state and end; the selected one whole on the right
    Panel {
        id: certListPanel
        key: "certList"
        heading: qsTrId("autopanel.title.panel.certs")
        edge: Tui.Center; size: 90; length: 85
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("certList")
        onClosed: App.panelClosed("certList")
        onChanged: App.panelChanged("certList", operation)
        Shortcut { sequence: "r"; onActivated: App.reloadMonitor("certList") }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.55
                Frame {
                    title: App.certListTitle
                    TableView {
                        id: certListTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.certList
                        onCurrentIndexChanged: App.monitorMoved("certList", index)
                        TableViewColumn { role: "host"; title: "NAME"; width: 0 }
                        TableViewColumn { role: "state"; title: "STATE"; width: 12 }
                        TableViewColumn { role: "expires"; title: "EXPIRES"; width: 11 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.certListDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.panel.reload"); toolTipText: App.tipMonitorReload; onClicked: App.reloadMonitor("certList") }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("certList") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // System › Audit log: the entries on the left, the selected one whole on the right
    Panel {
        id: auditPanel
        key: "audit"
        heading: qsTrId("autopanel.title.panel.audit")
        edge: Tui.Center; size: 90; length: 90
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("audit")
        onClosed: App.panelClosed("audit")
        onChanged: App.panelChanged("audit", operation)
        Shortcut { sequence: "r"; onActivated: App.reloadMonitor("audit") }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.55
                Frame {
                    title: App.auditTitle
                    TableView {
                        id: auditTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.audit
                        onCurrentIndexChanged: App.monitorMoved("audit", index)
                        TableViewColumn { role: "time"; title: "TIME"; width: 20 }
                        TableViewColumn { role: "actor"; title: "WHO"; width: 18 }
                        TableViewColumn { role: "action"; title: "ACTION"; width: 0 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.entry")
                    Text { text: App.auditDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.panel.reload"); toolTipText: App.tipMonitorReload; onClicked: App.reloadMonitor("audit") }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("audit") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // System › Login attempts: to the panel and over SSH, the selected one whole on the right
    Panel {
        id: loginsPanel
        key: "logins"
        heading: qsTrId("autopanel.title.panel.logins")
        edge: Tui.Center; size: 85; length: 90
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("logins")
        onClosed: App.panelClosed("logins")
        onChanged: App.panelChanged("logins", operation)
        Shortcut { sequence: "r"; onActivated: App.reloadMonitor("logins") }
        Flex {
            direction: Tui.Vertical
            // why the SSH logins are missing, when the journal could not be read
            Text { text: App.loginsNote; visible: App.loginsNoted; wrapMode: Tui.WordWrap; color: Theme.syntax.alert }
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.55
                Frame {
                    title: App.loginsTitle
                    TableView {
                        id: loginsTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.logins
                        onCurrentIndexChanged: App.monitorMoved("logins", index)
                        TableViewColumn { role: "time"; title: "TIME"; width: 20 }
                        TableViewColumn { role: "source"; title: "TO"; width: 6 }
                        TableViewColumn { role: "user"; title: "USER"; width: 0 }
                        TableViewColumn { role: "result"; title: "RESULT"; width: 10 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.entry")
                    Text { text: App.loginsDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.panel.reload"); toolTipText: App.tipMonitorReload; onClicked: App.reloadMonitor("logins") }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("logins") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // System › Open ports: the sockets on the left, the selected one whole on the right
    Panel {
        id: portsPanel
        key: "ports"
        heading: qsTrId("autopanel.title.panel.ports")
        edge: Tui.Center; size: 85; length: 85
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("ports")
        onClosed: App.panelClosed("ports")
        onChanged: App.panelChanged("ports", operation)
        Shortcut { sequence: "r"; onActivated: App.reloadMonitor("ports") }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.5
                Frame {
                    title: App.portsTitle
                    TableView {
                        id: portsTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.ports
                        onCurrentIndexChanged: App.monitorMoved("ports", index)
                        TableViewColumn { role: "proto"; title: "PROTO"; width: 6 }
                        TableViewColumn { role: "port"; title: "PORT"; width: 6 }
                        TableViewColumn { role: "address"; title: "LISTENS ON"; width: 16 }
                        TableViewColumn { role: "firewall"; title: "FIREWALL"; width: 10 }
                        TableViewColumn { role: "process"; title: "PROCESS"; width: 0 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.socket")
                    Text { text: App.portsDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.panel.reload"); toolTipText: App.tipMonitorReload; onClicked: App.reloadMonitor("ports") }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("ports") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // System › Metrics…, Memory…: a month of each component on the left, the
    // selected one whole on the right (memory.go)
    Panel {
        id: memoryPanel
        key: "memory"
        heading: qsTrId("autopanel.title.panel.memory")
        edge: Tui.Center; size: 90; length: 85
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("memory")
        onClosed: App.panelClosed("memory")
        onChanged: App.panelChanged("memory", operation)
        Shortcut { sequence: "r"; onActivated: App.reloadMonitor("memory") }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.64
                Frame {
                    title: App.memoryTitle
                    TableView {
                        id: memoryTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.memory
                        onCurrentIndexChanged: App.monitorMoved("memory", index)
                        // the days where no narrow screen cuts them: today is their end
                        TableViewColumn { role: "component"; title: "COMPONENT"; width: 16 }
                        TableViewColumn { role: "days"; title: "10 DAYS"; width: 10 }
                        TableViewColumn { role: "now"; title: "NOW"; width: 11 }
                        TableViewColumn { role: "peak"; title: "HIGHEST"; width: 11 }
                        TableViewColumn { role: "ceiling"; title: "CEILING"; width: 0 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.component")
                    // an editor nobody writes in: Tab goes to it, and the keys and
                    // the wheel reach what a small screen has no room for
                    Editor { text: App.memoryDetail; readOnly: true; wrap: true; lineNumbers: false; commandLine: false }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.panel.reload"); toolTipText: App.tipMonitorReload; onClicked: App.reloadMonitor("memory") }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("memory") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // System › Firewall: the rules on the left, the selected one whole on the
    // right; a refusal's commands there, with Copy (firewall.go)
    Panel {
        id: firewallPanel
        key: "firewall"
        heading: qsTrId("autopanel.title.panel.firewall")
        edge: Tui.Center; size: 90; length: 85
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("firewall")
        onClosed: App.panelClosed("firewall")
        onChanged: App.panelChanged("firewall", operation)
        Shortcut { sequence: "a"; onActivated: App.firewallAllow() }
        Shortcut { sequence: "v"; onActivated: App.firewallRevoke(firewallTable.currentIndex) }
        Shortcut { sequence: "o"; onActivated: App.firewallPlan() }
        Shortcut { sequence: "c"; onActivated: App.firewallConfirm() }
        Shortcut { sequence: "f"; onActivated: App.firewallDisable() }
        Shortcut { sequence: "y"; onActivated: App.firewallCopy() }
        Shortcut { sequence: "r"; onActivated: App.reloadFirewall() }
        Flex {
            direction: Tui.Vertical
            Text { text: App.firewallSummary; wrapMode: Tui.WordWrap }
            Text { text: App.firewallArmedText; visible: App.firewallArmed; wrapMode: Tui.WordWrap; color: Theme.syntax.alert }
            Text { text: App.firewallCopyNote; visible: App.firewallCopyShown }
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.55
                Frame {
                    title: App.firewallTitle
                    TableView {
                        id: firewallTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.firewallRules
                        onCurrentIndexChanged: App.firewallMoved(index)
                        TableViewColumn { role: "action"; title: "ACTION"; width: 8 }
                        TableViewColumn { role: "proto"; title: "PROTO"; width: 7 }
                        TableViewColumn { role: "ports"; title: "PORT"; width: 15 }
                        TableViewColumn { role: "from"; title: "FROM"; width: 0 }
                        TableViewColumn { role: "by"; title: "FOR"; width: 10 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.firewallDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flow {
                spacing: 1
                rowSpacing: 0
                Button { text: qsTrId("autopanel.button.firewall.allow"); toolTipText: App.tipFirewallAllow; onClicked: App.firewallAllow() }
                Button { text: qsTrId("autopanel.button.firewall.revoke"); toolTipText: App.tipFirewallRevoke; onClicked: App.firewallRevoke(firewallTable.currentIndex) }
                Button { text: qsTrId("autopanel.button.firewall.on"); toolTipText: App.tipFirewallOn; onClicked: App.firewallPlan() }
                Button { text: qsTrId("autopanel.button.firewall.confirm"); toolTipText: App.tipFirewallConfirm; onClicked: App.firewallConfirm() }
                Button { text: qsTrId("autopanel.button.firewall.off"); toolTipText: App.tipFirewallOff; onClicked: App.firewallDisable() }
                Button { text: qsTrId("autopanel.button.firewall.copy"); toolTipText: App.tipFirewallCopy; visible: App.firewallHasCommands; onClicked: App.firewallCopy() }
                Button { text: qsTrId("autopanel.button.panel.reload"); toolTipText: App.tipMonitorReload; onClicked: App.reloadFirewall() }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("firewall") }
            }
        }
    }

    // System › Host checks: the findings on the left, the selected one and
    // what to do about it on the right (firewall.go)
    Panel {
        id: checksPanel
        key: "checks"
        heading: qsTrId("autopanel.title.panel.checks")
        edge: Tui.Center; size: 85; length: 80
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.panelOpened("checks")
        onClosed: App.panelClosed("checks")
        onChanged: App.panelChanged("checks", operation)
        Shortcut { sequence: "r"; onActivated: App.reloadChecks() }
        Flex {
            direction: Tui.Vertical
            Split {
                Layout.fillHeight: true
                orientation: Tui.Horizontal
                ratio: 0.55
                Frame {
                    title: App.checksTitle
                    TableView {
                        id: checksTable
                        palette.highlight: Theme.document.highlight
                        palette.highlightedText: Theme.document.highlightedText
                        model: App.checks
                        onCurrentIndexChanged: App.checksMoved(index)
                        TableViewColumn { role: "severity"; title: ""; width: 8 }
                        TableViewColumn { role: "what"; title: "FINDING"; width: 0 }
                    }
                }
                Frame {
                    title: qsTrId("autopanel.title.pane.details")
                    Text { text: App.checksDetail; wrapMode: Tui.WordWrap }
                }
            }
            Flex {
                direction: Tui.Horizontal
                Text { text: " "; Layout.fillWidth: true }
                Button { text: qsTrId("autopanel.button.panel.reload"); toolTipText: App.tipMonitorReload; onClicked: App.reloadChecks() }
                Text { text: " " }
                Button { text: qsTrId("autopanel.button.panel.close"); toolTipText: App.tipPanelClose; onClicked: App.closePanel("checks") }
                Text { text: " "; Layout.fillWidth: true }
            }
        }
    }

    // Go › Terminal: shells on this host, a tab each (terminal.go). The strip
    // is the view's own: a tab per shell, + for another, ≡ for the tab's
    // menu, and _ (hide, its shells kept), the box (maximize) and x (stop
    // every shell and close). While a shell has the keyboard every key is its
    // program's but the ones hostKeys names; Ctrl+T leaves it for the
    // scrollback, where q and Esc hide the panel and the keys shadowed here
    // stay out of the Window's: Ctrl+C would quit the panel, and its shells.
    Panel {
        id: terminalPanel
        key: "terminal"
        heading: qsTrId("autopanel.title.panel.terminal")
        edge: Tui.Center; size: 80; length: 90
        closeOnQ: true; maximizable: true; closable: true
        onOpened: App.terminalOpened()
        onClosed: App.terminalClosed()
        onChanged: App.panelChanged("terminal", operation)
        Shortcut { sequence: "F11"; onActivated: terminalPanel.toggleMaximize() }
        Shortcut { sequence: "Ctrl+Tab"; onActivated: App.nextShell() }
        Shortcut { sequence: "Ctrl+Shift+Tab"; onActivated: App.previousShell() }
        Shortcut { sequence: "Ctrl+C"; onActivated: App.nothing() }
        Shortcut { sequence: "r"; onActivated: App.nothing() }
        TerminalTabs {
            id: terminalView
            windowButtons: true
            onAddRequested: App.newShell()
            onMinimizeRequested: terminalPanel.minimize()
            onMaximizeRequested: terminalPanel.toggleMaximize()
            onCloseRequested: App.stopShells()
            hostKeys: "F11, Ctrl+Tab, Ctrl+Shift+Tab"
            modeKey: "Ctrl+T"
            vimKeys: false
            emptyText: App.terminalEmpty   // a string: the host keeps it in the UI's language
            minimumContrast: 4.5
            palette.base: Theme.document.base
            palette.text: Theme.app.text
        }
    }

    // ---- the dialogs: the host fills a dialog's sources, then opens it by
    // id; each closes itself on its Close or Cancel and on Escape. A form
    // stays open on a refused answer, saying why under its fields; the host
    // closes it once the change is made ----
    Login { id: loginDialog }
    RouteDialog { id: routeDialog }
    BrowseDialog { id: browseDialog }
    SiteThemeDialog { id: siteThemeDialog }
    DriveDevicesDialog { id: driveDevicesDialog }
    ReviewDialog { id: reviewDialog }
    PlanDialog { id: planDialog }
    PromptDialog { id: promptDialog }
    SecretDialog { id: secretDialog }
    TotpDialog { id: totpDialog }
    OnceDialog { id: onceDialog }
    AppPasswordDialog { id: appPasswordDialog }
    DnsDialog { id: dnsDialog }
    UpdateDialog { id: updateDialog }
    ConfirmDialog { id: confirmDialog }
    Keys { id: keysDialog }
    About { id: aboutDialog }
}
