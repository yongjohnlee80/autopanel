package drive

import (
	"context"

	"github.com/yongjohnlee80/autopanel/internal/module"
)

// DeviceAsk is the param of the device verbs.
type DeviceAsk struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"` // the device's; the member's in the administrator's verbs
	Folder     int64  `json:"folder"`
	Write      bool   `json:"write"`
	Days       int64  `json:"days"`
	Passphrase string `json:"passphrase"`
}

// DeviceView is a device as its member sees it.
type DeviceView struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Folder int64  `json:"folder"`
	Write  bool   `json:"write"`
	Made   int64  `json:"made"`
	Seen   int64  `json:"seen"`
	Ends   int64  `json:"ends"`
}

// MadeDevice is a new device with what it signs in with. The secret is in
// this answer and nowhere else.
type MadeDevice struct {
	DeviceView
	User   string `json:"user"`
	Secret string `json:"secret"`
}

// MemberDevice is a member's device as an administrator sees it: not its
// name and not its folder, which are the member's words.
type MemberDevice struct {
	ID   int64 `json:"id"`
	Made int64 `json:"made"`
	Seen int64 `json:"seen"`
	Ends int64 `json:"ends"`
}

func (v Device) view() DeviceView {
	return DeviceView{ID: v.ID, Name: v.Name, Folder: v.Folder, Write: v.Write, Made: v.Made, Seen: v.Seen, Ends: v.Ends}
}

// deviceDays is the longest a device may be given an end for: ten years.
const deviceDays = 3650

func (m *Module) deviceAdd(ctx context.Context, p DeviceAsk) (MadeDevice, error) {
	who, err := m.member(ctx)
	if err != nil {
		return MadeDevice{}, err
	}
	if p.Days < 0 || p.Days > deviceDays {
		return MadeDevice{}, module.ErrInvalidParams
	}
	if err := m.people.Confirm(ctx, p.Passphrase); err != nil {
		return MadeDevice{}, err
	}
	ask := NewDevice{Name: p.Name, Folder: p.Folder, Write: p.Write}
	if p.Days > 0 {
		ask.Ends = m.drive.at() + p.Days*24*60*60
	}
	v, secret, err := m.drive.AddDevice(ctx, who.ID, ask)
	if err != nil {
		return MadeDevice{}, err
	}
	user, err := m.drive.nameOf(ctx, who.ID)
	if err != nil {
		return MadeDevice{}, err
	}
	return MadeDevice{DeviceView: v.view(), User: user, Secret: secret}, nil
}

func (m *Module) deviceList(ctx context.Context, _ struct{}) ([]DeviceView, error) {
	who, err := m.member(ctx)
	if err != nil {
		return nil, err
	}
	list, err := m.drive.Devices(ctx, who.ID)
	out := make([]DeviceView, 0, len(list))
	for _, v := range list {
		out = append(out, v.view())
	}
	return out, err
}

func (m *Module) deviceRevoke(ctx context.Context, p DeviceAsk) (struct{}, error) {
	who, err := m.member(ctx)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, m.drive.RevokeDevice(ctx, who.ID, p.ID)
}

func (m *Module) memberDevices(ctx context.Context, p DeviceAsk) ([]MemberDevice, error) {
	who, err := m.people.Caller(ctx)
	if err != nil {
		return nil, err
	}
	list, err := m.drive.MemberDevices(ctx, who.ID, p.Name)
	out := make([]MemberDevice, 0, len(list))
	for _, v := range list {
		out = append(out, MemberDevice{ID: v.ID, Made: v.Made, Seen: v.Seen, Ends: v.Ends})
	}
	return out, err
}

func (m *Module) memberDeviceRevoke(ctx context.Context, p DeviceAsk) (struct{}, error) {
	who, err := m.people.Caller(ctx)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, m.drive.RevokeMemberDevice(ctx, who.ID, p.Name, p.ID)
}
