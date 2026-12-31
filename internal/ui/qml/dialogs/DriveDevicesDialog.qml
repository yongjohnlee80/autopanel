// DriveDevicesDialog.qml — Users › Drives › Devices: a member's devices, the
// laptops and phones that open their drive. What the member called one, and
// which folder it is for, are the member's own and are not here (drives.go).

Dialog {
    title: qsTrId("autopanel.title.dialog.driveDevices")
    width: 72
    maxWidthPercent: 95
    maxHeightPercent: 60
    Frame {
        title: App.driveDevicesTitle
        TableView {
            id: driveDevicesTable
            palette.highlight: Theme.document.highlight
            palette.highlightedText: Theme.document.highlightedText
            model: App.driveDevices
            TableViewColumn { role: "made"; title: "ADDED"; width: 18 }
            TableViewColumn { role: "seen"; title: "LAST USED"; width: 0 }
            TableViewColumn { role: "ends"; title: "ENDS"; width: 18 }
        }
    }
    DialogButtonBox {
        Button { text: qsTrId("autopanel.button.drives.device"); toolTipText: App.tipDrivesDevice; DialogButtonBox.buttonRole: DialogButtonBox.ActionRole
                 onClicked: App.removeDriveDevice(driveDevicesTable.currentIndex) }
        Button { text: qsTrId("autopanel.button.dialog.close"); toolTipText: App.tipDialogClose; DialogButtonBox.buttonRole: DialogButtonBox.RejectRole }
    }
    onOpened: driveDevicesTable.forceActiveFocus()
}
