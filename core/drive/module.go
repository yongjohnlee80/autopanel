package drive

import (
	"context"

	"github.com/yongjohnlee80/autopanel/internal/module"
)

// THE VERBS — a member's drive, as the applications' page calls it. Each is
// a transaction of the store and touches no bucket. Who may do what is the
// table in access.go, read inside the transaction for every call.
//
// Decision: docs/decisions/drive.md

// Caller is who calls, as the drive needs to know them.
type Caller struct {
	ID      int64
	Session []byte // the SHA-256 of the session's cookie; none on the console
}

// People finds who calls.
type People interface {
	// Caller is the user a call is for: signed in from a browser, or on the
	// console. An error for no one, and for an API token: a token reaches no
	// drive.
	Caller(ctx context.Context) (Caller, error)
	// Confirm checks the caller's passphrase, asked again before a device is
	// made: ErrPassphrase for a wrong one, ErrWait after too many.
	Confirm(ctx context.Context, passphrase string) error
}

// Switch is whether the drive is on, on this host. It is off until an
// administrator turns it on.
type Switch interface {
	On(ctx context.Context) (bool, error)
	Set(ctx context.Context, on bool) error
}

// Module is drive.*.
type Module struct {
	drive  *Drive
	people People
	sw     Switch
	bucket *Buckets // nil: no bucket can be set, and the drive can't be turned on
	turned func(ctx context.Context)
	halt   func(ctx context.Context) (release func(), err error) // see SetHalt; nil: there is no process
	host   func() string                                         // see SetDeviceHost; nil: there is none
}

// SetDeviceHost gives the module the name of the host where devices open the
// drive, "" while there is none.
func (m *Module) SetDeviceHost(host func() string) { m.host = host }

// SetHalt gives the module what stops the drive's process, waits until it has
// stopped, and lets nothing start it before release.
func (m *Module) SetHalt(halt func(ctx context.Context) (release func(), err error)) { m.halt = halt }

// SetTurned gives the module what to call after the drive was turned on or
// off: the host starts its process, or stops it.
func (m *Module) SetTurned(turned func(ctx context.Context)) { m.turned = turned }

// SetBuckets gives the module where the contents are kept.
func (m *Module) SetBuckets(b *Buckets) { m.bucket = b }

// NewModule is the drive's verbs over d. With nothing given it only lists
// its contracts.
func NewModule(d *Drive, people People, sw Switch) *Module {
	return &Module{drive: d, people: people, sw: sw}
}

func (m *Module) Name() string { return "drive" }

func (m *Module) Errors() []module.PublicError {
	return []module.PublicError{
		{Err: ErrNotFound, Code: -32400, Name: "drive.not_found", Message: "no such file"},
		{Err: ErrNotYours, Code: -32401, Name: "drive.not_yours", Message: "that is not yours to change"},
		{Err: ErrBadName, Code: -32402, Name: "drive.bad_name", Message: "a name is 1 to 255 bytes, with no slash and no control character, and not . or .."},
		{Err: ErrNameTaken, Code: -32403, Name: "drive.name_taken", Message: "the folder has something of that name"},
		{Err: ErrNotAFolder, Code: -32404, Name: "drive.not_a_folder", Message: "that is no folder"},
		{Err: ErrTrashed, Code: -32405, Name: "drive.trashed", Message: "that is in the trash: restore it first"},
		{Err: ErrNotTrashed, Code: -32406, Name: "drive.not_trashed", Message: "only what is in the trash is restored or purged: put it in the trash first"},
		{Err: ErrFolderTrashed, Code: -32407, Name: "drive.folder_trashed", Message: "its folder is in the trash: restore the folder"},
		{Err: ErrCycle, Code: -32408, Name: "drive.cycle", Message: "a folder cannot move into itself or anything under it"},
		{Err: ErrTooDeep, Code: -32409, Name: "drive.too_deep", Message: "folders nest too deep"},
		{Err: ErrFolderFull, Code: -32410, Name: "drive.folder_full", Message: "the folder is full"},
		{Err: ErrTooManyNodes, Code: -32411, Name: "drive.too_many", Message: "the drive holds too many folders and files"},
		{Err: ErrOtherDrive, Code: -32412, Name: "drive.other_drive", Message: "a folder or a file stays in its owner's drive: share it instead"},
		{Err: ErrNoMember, Code: -32413, Name: "drive.no_member", Message: "no enabled member has that name"},
		{Err: ErrBadShare, Code: -32414, Name: "drive.bad_share", Message: "a share is read, write or none, with a member who is not the owner"},
		{Err: ErrTooManyShares, Code: -32415, Name: "drive.too_many_shares", Message: "shared with too many members"},
		{Err: ErrQuotaFull, Code: -32416, Name: "drive.full", Message: "the drive is full"},
		{Err: ErrTooLarge, Code: -32417, Name: "drive.too_large", Message: "the file is too large"},
		{Err: ErrBusy, Code: -32418, Name: "drive.busy", Message: "too many uploads at once; try again shortly"},
		{Err: ErrQuotaInUse, Code: -32419, Name: "drive.quota_in_use", Message: "the drive holds more than that"},
		{Err: ErrOff, Code: -32420, Name: "drive.off", Message: "the drive is off on this host"},
		{Err: ErrNotMember, Code: -32421, Name: "drive.not_member", Message: "the drive is a member's, signed in: a token reaches no drive"},
		{Err: ErrLocked, Code: -32422, Name: "drive.locked", Message: "the vault is locked: log in on the host first"},
		{Err: ErrNoBucket, Code: -32423, Name: "drive.no_bucket", Message: "no bucket is set: set one first (drive.bucket.set)"},
		{Err: ErrBadBucket, Code: -32424, Name: "drive.bad_bucket", Message: "the bucket's settings can't be used"},
		{Err: ErrBucketInUse, Code: -32425, Name: "drive.bucket_in_use", Message: "the bucket holds members' contents: only its key can change until none is left"},
		{Err: ErrBucketOn, Code: -32426, Name: "drive.bucket_on", Message: "turn the drive off before another bucket is set"},
		{Err: ErrProbe, Code: -32427, Name: "drive.bucket_failed", Message: "the bucket could not be written, read and cleared with these settings: nothing was changed"},
		{Err: ErrNotAsKept, Code: -32428, Name: "drive.not_as_kept", Message: "that is not the bucket that is set, or not how many deletes it is owed: read drive.bucket.get again"},
		{Err: ErrNoDevice, Code: -32429, Name: "drive.no_device", Message: "no such device"},
		{Err: ErrBadDevice, Code: -32430, Name: "drive.bad_device", Message: "a device has a name of 1 to 64 letters, a folder you may open or none, and an end to come or none"},
		{Err: ErrTooManyDevices, Code: -32431, Name: "drive.too_many_devices", Message: "too many devices: revoke one first"},
		{Err: ErrPassphrase, Code: -32432, Name: "drive.wrong_passphrase", Message: "that is not your passphrase"},
		{Err: ErrWait, Code: -32433, Name: "drive.wait", Message: "too many wrong passphrases; wait and try again"},
	}
}

const (
	since        = 13
	devicesSince = 15
)

func (m *Module) Verbs() []module.Verb {
	// A member's verb names their own files: nothing of its param is recorded.
	mine := func(c module.Contract) module.Contract {
		c.Area, c.Since, c.Session, c.App, c.Personal = "drive", since, true, true, true
		return c
	}
	admin := func(c module.Contract) module.Contract {
		c.Area, c.Since, c.Session = "drive.admin", since, true
		return c
	}
	device := func(c module.Contract) module.Contract { c.Since = devicesSince; return c }
	return []module.Verb{
		module.Handle(mine(module.Contract{Verb: "drive.list", Param: "{folder?, of?: trash | shared, after?}", Result: "{path: [{id, name}], nodes: [{id, kind, name, size, changed, owner?, added_by?, mine, write}], next?}",
			Doc: "One page of a folder you may read (none: the root of your drive), of your trash, or of what other members shared with you. after is the next of the page before."}), m.list),
		module.Handle(mine(module.Contract{Verb: "drive.folder.add", Mutates: true, Param: "{folder?, name}", Result: "{id, kind, name, ...}",
			Doc: "Makes a folder in a folder you may change (none: the root of your drive). In a folder shared with you it is the folder owner's, and counts in their drive."}), m.folderAdd),
		module.Handle(mine(module.Contract{Verb: "drive.node.rename", Mutates: true, Param: "{id, name}", Result: "{id, kind, name, ...}",
			Doc: "Renames a folder or a file: yours, or one under a folder shared with you to change."}), m.rename),
		module.Handle(mine(module.Contract{Verb: "drive.node.move", Mutates: true, Param: "{id, to?}", Result: "{id, kind, name, ...}",
			Doc: "Moves a folder or a file into the folder to (none: the drive's root), within one drive. Yours moves anywhere in your drive. One under a folder shared with you to change moves only within that folder."}), m.move),
		module.Handle(mine(module.Contract{Verb: "drive.node.trash", Mutates: true, Param: "{id}",
			Doc: "Puts a folder or a file of yours in the trash, with what is under it. It still counts against your quota, and can be restored."}), m.trash),
		module.Handle(mine(module.Contract{Verb: "drive.node.restore", Mutates: true, Param: "{id}", Result: "{id, kind, name, ...}",
			Doc: "Takes a folder or a file of yours out of the trash, back into the folder it was in."}), m.restore),
		module.Handle(mine(module.Contract{Verb: "drive.node.purge", Mutates: true, Param: "{id?, old?}",
			Doc: "Removes a folder or a file of yours that is in the trash for good, with what is under it, and gives its space back. With old: true nothing is removed but the contents files had before they were replaced: this one's (no id: the whole drive's), in the trash or not."}), m.purge),
		module.Handle(mine(module.Contract{Verb: "drive.share.set", Mutates: true, Param: "{id, member, access: read | write | none}",
			Doc: "Shares a folder or a file of yours with a named member, to read or to change, or ends that share. A folder's share covers what is under it, now and later."}), m.shareSet),
		module.Handle(mine(module.Contract{Verb: "drive.share.list", Param: "{id}", Result: "[{member, access}]",
			Doc: "The members a folder or a file of yours is shared with."}), m.shareList),
		module.Handle(mine(module.Contract{Verb: "drive.quota", Result: "{allowed, used, reserved, trash, kept, nodes, device_host}",
			Doc: "Your drive's figures, in bytes: what it may hold, what it holds, what uploads under way have reserved, and what you could purge: the trash, and the old contents of replaced files. device_host is the name of the host where your devices open the drive, empty while there is none."}), m.quota),

		module.Handle(mine(module.Contract{Verb: "drive.upload.begin", Mutates: true, Param: "{folder?, name, replace?, number?, size} or {file, size}", Result: "{ticket}",
			Doc: "Asks to upload a file of exactly size bytes into a folder you may change (none: the root of your drive), or a new content for the file you may change. replace: true puts it in the place of a file of that name. number: true gives it the next free name when that one is taken, which the upload's answer has. The ticket is good once, in this session, for 15 minutes: PUT the bytes to /v1/drive/upload/<ticket>."}), m.uploadBegin),
		module.Handle(mine(module.Contract{Verb: "drive.upload.get", Param: "{ticket}", Result: "{state: waiting | sending | kept | not_kept, now?: file | trash | replaced | removed, id?, name?}",
			Doc: "What became of an upload of yours, by its ticket, for when its answer was lost. waiting: the ticket can still be used. not_kept: no file was made, and none will be. kept: it was, and now is where its content is; id and name are the file's as it is now, while you may read it. No such file is no answer to whether it was kept: an upload is forgotten a while after its content is gone. It changes nothing but this: an upload whose sender has been silent for longer than it may be is ended, as the hourly pass would end it."}), m.uploadGet),
		module.Handle(mine(module.Contract{Verb: "drive.upload.cancel", Mutates: true, Param: "{ticket}", Result: "as drive.upload.get",
			Doc: "Ends an upload of yours whose bytes have not come yet: its ticket is good for nothing from then on, and its place and room are free. One that is being sent, or is over, is left as it is. Answers what became of it."}), m.uploadCancel),
		module.Handle(mine(module.Contract{Verb: "drive.node.previous.list", Param: "{id, after?}", Result: "{versions: [{content, size, kept, by}], next?}",
			Doc: "What a file of yours held before it was replaced, the latest first, a hundred at a time; kept is when it was replaced, by who uploaded it. They are kept for 30 days, a hundred of a file at most, and are its owner's alone to see."}), m.previousList),
		module.Handle(mine(module.Contract{Verb: "drive.node.previous.restore", Mutates: true, Param: "{id, content}", Result: "{id, kind, name, ...}",
			Doc: "Gives a file of yours a content it held before. The one it has now is kept in its place, so this can be undone the same way."}), m.previousRestore),

		module.Handle(device(mine(module.Contract{Verb: "drive.device.add", Mutates: true, Param: "{passphrase, name, folder?, write?, days?}", Result: "{id, user, secret, name, folder, write, made, seen, ends}",
			Doc: "Makes a way into your drive for one device, with your passphrase asked again. It signs in as user with secret, which is shown this once. folder: it opens that folder alone (none: all you may open). write: true lets it change what you may change; without it, it reads. days: it stops working after so many (none: until it is revoked)."})), m.deviceAdd),
		module.Handle(device(mine(module.Contract{Verb: "drive.device.list", Result: "[{id, name, folder, folder_name?, write, made, seen, ends}]",
			Doc: "Your devices, the oldest first. folder_name is there while you can open the folder it is bound to. seen is when one was last used, to the minute (0: never); ends is when it stops working (0: when it is revoked)."})), m.deviceList),
		module.Handle(device(mine(module.Contract{Verb: "drive.device.revoke", Mutates: true, Param: "{id}",
			Doc: "Ends a device of yours. What it is sending or reading stops within a minute; what it uploaded stays."})), m.deviceRevoke),

		module.Handle(admin(module.Contract{Verb: "drive.get", Discloses: module.Plain, Result: "{on}",
			Doc: "Whether the drive is on, on this host."}), m.get),
		module.Handle(admin(module.Contract{Verb: "drive.set", Mutates: true, Privileged: true, Param: "{on}", Result: "{on}",
			Doc: "Turns the drive on or off for every member. Off, no member's verb answers; nothing is removed. On needs a bucket."}), m.set),
		module.Handle(admin(module.Contract{Verb: "drive.bucket.get", Discloses: module.Plain, Result: "{endpoint, region, bucket, path_style, key_id, owed}",
			Doc: "Where the files' contents are kept. owed is how many removed contents the bucket still has to delete. The key's secret is shown by no verb."}), m.bucketGet),
		module.Handle(admin(module.Contract{Verb: "drive.sweep.get", Discloses: module.Plain, Result: "{owed, late, astray, tried, why, failed, whole, listed, unknown, names, others}",
			Doc: "How the bucket's clean-up stands. owed is how many removed contents it still has to delete, late those that have waited for a day. astray names the members whose drive's figures are not the sum of its contents. tried, whole and listed are when the last sweep ended, the last that did all of it, and the last whole list of the bucket's objects; 0 is not since the core started or the bucket was set. why is what stopped or failed the last sweep: keeps_old (the bucket keeps old versions of what is removed), bucket, core or time. unknown is how many objects no content has, names ten of them at most, others how many are not the drive's."}), m.sweepGet),
		// Not a browser session's: the secret is typed on the host.
		module.Handle(module.Contract{Verb: "drive.bucket.set", Area: "drive.admin", Since: since, Mutates: true, Privileged: true,
			Param: "{endpoint, region, bucket, path_style?, key_id, secret}", Result: "{endpoint, region, bucket, path_style, key_id}",
			Doc: "Keeps the files' contents in an S3-compatible bucket, encrypted on this host. The bucket is tried before it is kept, and one that keeps old versions of its objects is refused. While it holds any content only key_id and secret can change; another bucket needs the drive off and no content left. The endpoint is https; http is taken only for a loopback address."}, m.bucketSet),
		module.Handle(module.Contract{Verb: "drive.bucket.leave", Area: "drive.admin", Since: since, Mutates: true, Privileged: true, Param: "{endpoint, region, bucket, path_style?, owed}",
			Doc: "Gives up on what the bucket is still owed (drive.bucket.get), so that another can be set. For a bucket that can't be reached any more: try a new key for it first (drive.bucket.set). The objects, old versions of them and unfinished uploads stay there, may be billed, and nothing removes them later. Needs the drive off and no file left in any drive; endpoint, region, bucket, path_style and owed must be what drive.bucket.get answers."}, m.bucketLeave),
		module.Handle(admin(module.Contract{Verb: "drive.usage", Discloses: module.Plain, Result: "[{member, allowed, used, reserved, trash, kept, nodes}]",
			Doc: "Each drive's size, in bytes and in folders and files. No name of a file, and no file."}), m.usage),
		module.Handle(device(admin(module.Contract{Verb: "drive.member.devices", Discloses: module.Plain, Param: "{name}", Result: "[{id, made, seen, ends}]",
			Doc: "The devices of the member name. What the member called them, and which folder one is for, are the member's own to see."})), m.memberDevices),
		module.Handle(device(admin(module.Contract{Verb: "drive.member.device.revoke", Mutates: true, Param: "{name, id}",
			Doc: "Ends a device of the member name: a lost laptop's, say. What it uploaded stays."})), m.memberDeviceRevoke),
		module.Handle(admin(module.Contract{Verb: "drive.quota.set", Mutates: true, Param: "{name, allowed}", Result: "{member, allowed, used, reserved}",
			Doc: "Sets how many bytes the drive of the member name may hold. A figure below what it holds is refused."}), m.quotaSet),
		module.Handle(admin(module.Contract{Verb: "drive.remove", Mutates: true, Privileged: true, Param: "{name}",
			Doc: "Removes the drive of the member name whole: every folder, file and share of it. It cannot be undone."}), m.remove),
	}
}

// member is the caller of a member's verb, once the drive is on.
func (m *Module) member(ctx context.Context) (Caller, error) {
	on, err := m.sw.On(ctx)
	switch {
	case err != nil:
		return Caller{}, err
	case !on:
		return Caller{}, ErrOff
	}
	return m.people.Caller(ctx)
}

// ListAsk is drive.list's param.
type ListAsk struct {
	Folder int64  `json:"folder"`
	Of     string `json:"of"`
	After  string `json:"after"`
}

func (m *Module) list(ctx context.Context, p ListAsk) (Listing, error) {
	who, err := m.member(ctx)
	if err != nil {
		return Listing{}, err
	}
	return m.drive.List(ctx, who.ID, p.Of, p.Folder, p.After)
}

// NodeAsk names a node, and what a verb takes with it.
type NodeAsk struct {
	ID     int64  `json:"id"`
	Folder int64  `json:"folder"`
	To     int64  `json:"to"`
	Name   string `json:"name"`
	Old    bool   `json:"old"`
}

// NodeView is a node as a verb answers the one it changed.
type NodeView struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Changed int64  `json:"changed"`
}

// changed answers the node a verb changed.
func changed(n Node, err error) (NodeView, error) {
	if err != nil {
		return NodeView{}, err
	}
	return NodeView{ID: n.ID, Kind: n.Kind, Name: n.Name, Size: n.Size, Changed: n.Changed}, nil
}

func (m *Module) folderAdd(ctx context.Context, p NodeAsk) (NodeView, error) {
	who, err := m.member(ctx)
	if err != nil {
		return NodeView{}, err
	}
	return changed(m.drive.AddFolder(ctx, who.ID, p.Folder, p.Name))
}

func (m *Module) rename(ctx context.Context, p NodeAsk) (NodeView, error) {
	who, err := m.member(ctx)
	if err != nil {
		return NodeView{}, err
	}
	return changed(m.drive.Rename(ctx, who.ID, p.ID, p.Name))
}

func (m *Module) move(ctx context.Context, p NodeAsk) (NodeView, error) {
	who, err := m.member(ctx)
	if err != nil {
		return NodeView{}, err
	}
	return changed(m.drive.Move(ctx, who.ID, p.ID, p.To))
}

func (m *Module) trash(ctx context.Context, p NodeAsk) (struct{}, error) {
	who, err := m.member(ctx)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, m.drive.Trash(ctx, who.ID, p.ID)
}

func (m *Module) restore(ctx context.Context, p NodeAsk) (NodeView, error) {
	who, err := m.member(ctx)
	if err != nil {
		return NodeView{}, err
	}
	return changed(m.drive.Restore(ctx, who.ID, p.ID))
}

func (m *Module) purge(ctx context.Context, p NodeAsk) (struct{}, error) {
	who, err := m.member(ctx)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, m.drive.Purge(ctx, who.ID, p.ID, p.Old)
}

// ShareAsk is drive.share.set's param, and drive.share.list's.
type ShareAsk struct {
	ID     int64  `json:"id"`
	Member string `json:"member"`
	Access string `json:"access"`
}

func (m *Module) shareSet(ctx context.Context, p ShareAsk) (struct{}, error) {
	who, err := m.member(ctx)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, m.drive.SetShare(ctx, who.ID, p.ID, p.Member, p.Access)
}

func (m *Module) shareList(ctx context.Context, p ShareAsk) ([]Shared, error) {
	who, err := m.member(ctx)
	if err != nil {
		return nil, err
	}
	return m.drive.Shares(ctx, who.ID, p.ID)
}

// OwnUsage is a drive's figures as its member is told them.
type OwnUsage struct {
	Usage
	DeviceHost string `json:"device_host"` // "": devices open no drive here
}

func (m *Module) quota(ctx context.Context, _ struct{}) (out OwnUsage, err error) {
	who, err := m.member(ctx)
	if err != nil {
		return OwnUsage{}, err
	}
	if m.host != nil {
		out.DeviceHost = m.host()
	}
	out.Usage, err = m.drive.QuotaOf(ctx, who.ID)
	return out, err
}

// UploadAsk is drive.upload.begin's param: a folder and a name, or the file
// whose content is replaced.
type UploadAsk struct {
	Folder  int64  `json:"folder"`
	Name    string `json:"name"`
	Replace bool   `json:"replace"`
	Number  bool   `json:"number"`
	File    int64  `json:"file"`
	Size    *int64 `json:"size"`
}

// Ticket is drive.upload.begin's answer.
type Ticket struct {
	Ticket string `json:"ticket"`
}

func (m *Module) uploadGet(ctx context.Context, p Ticket) (Outcome, error) {
	who, err := m.member(ctx)
	if err != nil {
		return Outcome{}, err
	}
	return m.drive.Outcome(ctx, who.ID, p.Ticket)
}

func (m *Module) uploadCancel(ctx context.Context, p Ticket) (Outcome, error) {
	who, err := m.member(ctx)
	if err != nil {
		return Outcome{}, err
	}
	return m.drive.Cancel(ctx, who.ID, p.Ticket)
}

// PreviousAsk is drive.node.previous.*'s param.
type PreviousAsk struct {
	ID      int64  `json:"id"`
	After   string `json:"after"`
	Content int64  `json:"content"`
}

func (m *Module) previousList(ctx context.Context, p PreviousAsk) (PreviousPage, error) {
	who, err := m.member(ctx)
	if err != nil {
		return PreviousPage{}, err
	}
	return m.drive.Previous(ctx, who.ID, p.ID, p.After)
}

func (m *Module) previousRestore(ctx context.Context, p PreviousAsk) (Entry, error) {
	who, err := m.member(ctx)
	if err != nil {
		return Entry{}, err
	}
	return m.drive.RestorePrevious(ctx, who.ID, p.ID, p.Content)
}

func (m *Module) uploadBegin(ctx context.Context, p UploadAsk) (Ticket, error) {
	if m.bucket != nil { // from the look at the switch until the row is there
		m.bucket.door.RLock()
		defer m.bucket.door.RUnlock()
	}
	who, err := m.member(ctx)
	if err != nil {
		return Ticket{}, err
	}
	// The size is said, not left out: a file of no bytes is asked for with 0.
	if p.Size == nil || *p.Size < 0 || p.File != 0 && (p.Folder != 0 || p.Name != "" || p.Replace || p.Number) || p.Replace && p.Number {
		return Ticket{}, module.ErrInvalidParams
	}
	t, err := m.drive.Begin(ctx, who.ID, who.Session, Upload{Folder: p.Folder, Name: p.Name, Replace: p.Replace, Number: p.Number, File: p.File, Size: *p.Size})
	return Ticket{Ticket: t}, err
}

// State is drive.get's answer, and drive.set's param and answer.
type State struct {
	On bool `json:"on"`
}

func (m *Module) get(ctx context.Context, _ struct{}) (State, error) {
	on, err := m.sw.On(ctx)
	return State{On: on}, err
}

func (m *Module) set(ctx context.Context, p State) (State, error) {
	if m.bucket != nil {
		m.bucket.door.Lock()
		defer m.bucket.door.Unlock()
	}
	if p.On {
		if _, err := m.settings(ctx); err != nil {
			return State{}, err
		}
	}
	if err := m.sw.Set(ctx, p.On); err != nil {
		return State{}, err
	}
	if m.turned != nil {
		m.turned(ctx)
	}
	return p, nil
}

func (m *Module) settings(ctx context.Context) (Settings, error) {
	if m.bucket == nil {
		return Settings{}, ErrNoBucket
	}
	return m.bucket.Settings(ctx)
}

// BucketKept is drive.bucket.get's answer.
type BucketKept struct {
	Bucket
	Owed int64 `json:"owed"`
}

func (m *Module) bucketGet(ctx context.Context, _ struct{}) (BucketKept, error) {
	if m.bucket == nil {
		return BucketKept{}, ErrNoBucket
	}
	b, owed, err := m.bucket.Kept(ctx)
	return BucketKept{Bucket: b, Owed: owed}, err
}

func (m *Module) bucketLeave(ctx context.Context, p Leaving) (struct{}, error) {
	if m.bucket == nil {
		return struct{}{}, ErrNoBucket
	}
	if m.turned != nil { // refused, the process may be wanted again; done, it is not
		defer m.turned(ctx)
	}
	return struct{}{}, m.bucket.Leave(ctx, p, m.halt)
}

// BucketAsk is drive.bucket.set's param.
type BucketAsk struct {
	Bucket
	Secret string `json:"secret"`
}

func (m *Module) bucketSet(ctx context.Context, p BucketAsk) (Bucket, error) {
	if m.bucket == nil {
		return Bucket{}, ErrNoBucket
	}
	return m.bucket.Set(ctx, p.Bucket, p.Secret)
}

func (m *Module) usage(ctx context.Context, _ struct{}) ([]Usage, error) {
	return m.drive.Usages(ctx)
}

// QuotaAsk names a member's drive, and for drive.quota.set what it may hold.
// The member is "name" so that the audit log's entry of an administrator's
// act names whose drive it was.
type QuotaAsk struct {
	Name    string `json:"name"`
	Allowed int64  `json:"allowed"`
}

func (m *Module) quotaSet(ctx context.Context, p QuotaAsk) (Usage, error) {
	who, err := m.people.Caller(ctx)
	if err != nil {
		return Usage{}, err
	}
	if p.Allowed < 0 {
		return Usage{}, module.ErrInvalidParams
	}
	return m.drive.SetQuota(ctx, who.ID, p.Name, p.Allowed)
}

func (m *Module) remove(ctx context.Context, p QuotaAsk) (struct{}, error) {
	who, err := m.people.Caller(ctx)
	if err != nil {
		return struct{}{}, err
	}
	return struct{}{}, m.drive.RemoveDrive(ctx, who.ID, p.Name)
}
