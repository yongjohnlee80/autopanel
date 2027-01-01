// SiteThemeDialog.qml — Sites › Sites › Theme: the theme that lays out a site's
// pages, of the kit's and of this host's own. The one it has is marked ●.
//
// Enter on a row, or OK, takes it (themes.go).

Dialog {
    title: qsTrId("autopanel.title.prompt.siteTheme")
    width: 60
    maxWidthPercent: 90
    maxHeightPercent: 60
    Flex {
        direction: Tui.Vertical
        Text { text: App.siteThemeAsk; wrapMode: Tui.WordWrap }
        TableView {
            id: siteThemeList
            Layout.fillHeight: true
            palette.highlight: Theme.document.highlight
            palette.highlightedText: Theme.document.highlightedText
            model: App.siteThemeChoices
            currentIndex: App.siteThemeAt
            onActivated: App.siteThemeChosen(index)
            TableViewColumn { role: "mark"; title: ""; width: 2 }
            TableViewColumn { role: "name"; title: "NAME"; width: 0 }
            TableViewColumn { role: "whose"; title: "FROM"; width: 16 }
        }
    }
    DialogButtonBox {
        Button { text: qsTrId("autopanel.button.dialog.ok"); toolTipText: App.tipPromptOK; DialogButtonBox.buttonRole: DialogButtonBox.ActionRole
                 onClicked: App.siteThemeChosen(siteThemeList.currentIndex) }
        Button { text: qsTrId("autopanel.button.dialog.cancel"); toolTipText: App.tipDialogCancel; DialogButtonBox.buttonRole: DialogButtonBox.RejectRole }
    }
    onOpened: siteThemeList.forceActiveFocus()
}
