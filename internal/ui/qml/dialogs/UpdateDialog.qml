// UpdateDialog.qml — System › Update…: the AutoPanel that runs, the newest one
// released, and the line an administrator runs on the server to upgrade. The
// panel only says the line: it never downloads or installs a release. The mail
// server beside what this AutoPanel has for it, and the way to its review.

Dialog {
    title: qsTrId("autopanel.title.dialog.update")
    width: 104
    maxWidthPercent: 95
    Flex {
        direction: Tui.Vertical
        Text { text: App.updateText; wrapMode: Tui.WordWrap }
        Text { text: " "; visible: App.updateNewer }
        Text { text: qsTrId("autopanel.label.update.how"); visible: App.updateNewer; wrapMode: Tui.WordWrap }
        Text { text: App.updateLine; visible: App.updateNewer; wrapMode: Tui.WordWrap; color: Theme.syntax.string }
        Text { text: " "; visible: App.updateNewer }
        Text { text: qsTrId("autopanel.label.update.after"); visible: App.updateNewer; wrapMode: Tui.WordWrap }
        Text { text: App.updateNote; visible: App.updateNoteShown; wrapMode: Tui.WordWrap; color: Theme.syntax.comment }
    }
    DialogButtonBox {
        Button { text: qsTrId("autopanel.button.update.copy"); toolTipText: App.tipUpdateCopy; visible: App.updateNewer; DialogButtonBox.buttonRole: DialogButtonBox.ActionRole
                 onClicked: App.updateCopy() }
        Button { text: qsTrId("autopanel.button.update.mail"); toolTipText: App.tipUpdateMail; visible: App.updateMailOffered; DialogButtonBox.buttonRole: DialogButtonBox.ActionRole
                 onClicked: App.updateMail() }
        Button { text: qsTrId("autopanel.button.update.ask"); toolTipText: App.tipUpdateAsk; enabled: App.updateCheck; DialogButtonBox.buttonRole: DialogButtonBox.ActionRole
                 onClicked: App.updateAsk() }
        Button { text: App.updateToggle; toolTipText: App.tipUpdateToggle; DialogButtonBox.buttonRole: DialogButtonBox.ActionRole
                 onClicked: App.updateToggleCheck() }
        Button { text: qsTrId("autopanel.button.dialog.close"); toolTipText: App.tipDialogClose; DialogButtonBox.buttonRole: DialogButtonBox.RejectRole }
    }
}
