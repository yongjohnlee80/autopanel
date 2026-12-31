package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/yongjohnlee80/autopanel/core/audit"
	coredrive "github.com/yongjohnlee80/autopanel/core/drive"
	hostdrive "github.com/yongjohnlee80/autopanel/host/drive"
	hostgate "github.com/yongjohnlee80/autopanel/host/gate"
	"github.com/yongjohnlee80/autopanel/internal/auth"
)

// driveCore is what the drive's process is answered. Who asks is found here,
// from the browser's request as it came, by the browser login's own checks;
// what they may do is the drive's to say (core/drive).
//
// Decision: docs/decisions/drive.md#the-drives-process
type driveCore struct {
	drive *coredrive.Drive
	sw    coredrive.Switch
	keep  *coredrive.Buckets
	api   *apiModule
	log   *slog.Logger
	// turned asks for another look at whether the process is to run; nil for
	// none.
	turned func(ctx context.Context)
}

// driveWanted reports whether the drive's process is to run: while the drive
// is on, and while it is off for as long as the bucket is owed a delete. Then
// the process only sweeps, since the core gives it no transfer.
func driveWanted(ctx context.Context, sw coredrive.Switch, d *coredrive.Drive) (bool, error) {
	on, err := sw.On(ctx)
	if err != nil || on {
		return on, err
	}
	return d.Owing(ctx)
}

// tidied is the drive's pass, and a look after each one: it can leave a
// content dead with the drive off.
type tidied struct {
	*coredrive.Drive
	turned func(ctx context.Context)
}

func (t tidied) Tidy(ctx context.Context) (coredrive.Tidied, error) {
	defer t.turned(ctx)
	return t.Drive.Tidy(ctx)
}

// on reports whether the drive is on. A setting that can't be read is off.
func (c driveCore) on(ctx context.Context) bool {
	on, err := c.sw.On(ctx)
	if err != nil {
		c.log.Error("drive: whether it is on could not be read", "err", err)
	}
	return err == nil && on
}

// signedIn is the member a request is from, and their session. The request
// was sent to the application host, by one of the methods given. A change
// carries the three checks every change on the application host does: the
// session, the page's own origin, and its second token. A read is a link the
// browser follows, which can carry the cookie alone.
func (c driveCore) signedIn(ctx context.Context, r hostdrive.Request, change bool, methods ...string) (who int64, session []byte, _ hostdrive.Status) {
	if c.api.sessions == nil || c.api.appHostOf(hostgate.HostApp) == "" || !c.on(ctx) {
		return 0, nil, hostdrive.Unavailable
	}
	if _, _, ours := c.api.sentTo(hostgate.HostApp, r.Authority); !ours || !slices.Contains(methods, r.Method) || !c.api.reachable(hostgate.HostApp, r.Client) {
		return 0, nil, hostdrive.Forbidden
	}
	s, u, err := c.api.resolve(ctx, r.Session, hostgate.HostApp)
	switch {
	case errors.Is(err, auth.ErrNoSession):
		return 0, nil, hostdrive.SignIn
	case err != nil:
		c.log.Error("drive: a session could not be read", "err", err, "request", printable(r.ID, 64))
		return 0, nil, hostdrive.Unavailable
	case change && (!c.api.sameOrigin(hostgate.HostApp, r.Authority, r.Origin, r.FetchSite) || !c.api.sessions.CSRF(s, r.Session, r.CSRF)),
		u.MustChange:
		return 0, nil, hostdrive.Forbidden
	}
	h := auth.SessionHash(r.Session)
	return u.ID, h[:], hostdrive.OK
}

// settings are the bucket's while the drive is on: what every step of a
// transfer needs. There are none for a drive that is off.
func (c driveCore) settings(ctx context.Context) (coredrive.Settings, hostdrive.Status) {
	if !c.on(ctx) {
		return coredrive.Settings{}, hostdrive.Unavailable
	}
	return c.bucket(ctx)
}

// sweepable are the settings also while a drive that is off is owed a
// delete.
func (c driveCore) sweepable(ctx context.Context) (coredrive.Settings, hostdrive.Status) {
	wanted, err := driveWanted(ctx, c.sw, c.drive)
	if err != nil {
		return coredrive.Settings{}, c.status("whether anything is owed", err)
	}
	if !wanted {
		return coredrive.Settings{}, hostdrive.Unavailable
	}
	return c.bucket(ctx)
}

// bucket is what is kept: none before the vault is open.
func (c driveCore) bucket(ctx context.Context) (coredrive.Settings, hostdrive.Status) {
	s, err := c.keep.Settings(ctx)
	switch {
	case errors.Is(err, coredrive.ErrLocked), errors.Is(err, coredrive.ErrNoBucket):
		return coredrive.Settings{}, hostdrive.Unavailable // a state of the host, not a failure to log at every question
	case err != nil:
		return coredrive.Settings{}, c.status("settings", err)
	}
	return s, hostdrive.OK
}

func (c driveCore) Settings(ctx context.Context) (hostdrive.Settings, hostdrive.Status) {
	s, st := c.sweepable(ctx)
	if st != hostdrive.OK {
		return hostdrive.Settings{}, st
	}
	return hostdrive.Settings{Generation: s.Generation, Endpoint: s.Endpoint, Region: s.Region, Bucket: s.Name, PathStyle: s.PathStyle,
		KeyID: s.KeyID, Secret: s.Secret, KeyGen: s.KeyGen, Key: s.Key}, hostdrive.OK
}

// status is a refusal as the process is told it. What it does not know is a
// failure of the core's, logged here and nowhere said.
func (c driveCore) status(what string, err error) hostdrive.Status {
	switch {
	case err == nil:
		return hostdrive.OK
	case errors.Is(err, coredrive.ErrNotMember):
		return hostdrive.SignIn
	case errors.Is(err, coredrive.ErrNotFound):
		return hostdrive.NotFound
	case errors.Is(err, coredrive.ErrTrashed):
		return hostdrive.Trashed
	case errors.Is(err, coredrive.ErrNoUpload):
		return hostdrive.NoUpload
	case errors.Is(err, coredrive.ErrStopped), errors.Is(err, coredrive.ErrBadKey), errors.Is(err, coredrive.ErrNotYet):
		return hostdrive.Stopped
	}
	c.log.Error("drive: a question of its process failed", "question", what, "err", err)
	return hostdrive.Unavailable
}

func (c driveCore) Claim(ctx context.Context, q hostdrive.ClaimAsk) (hostdrive.Claimed, hostdrive.Status) {
	who, session, st := c.signedIn(ctx, q.Request, true, http.MethodPut)
	if st != hostdrive.OK {
		return hostdrive.Claimed{}, st
	}
	// The settings before the claim: a ticket is spent only when there is a
	// bucket to send to.
	keep, st := c.settings(ctx)
	if st != hostdrive.OK {
		return hostdrive.Claimed{}, st
	}
	got, err := c.drive.Claim(ctx, q.Ticket, who, session)
	if err != nil {
		return hostdrive.Claimed{}, c.status("claim", err)
	}
	return hostdrive.Claimed{Content: got.Content, Object: got.Object, Size: got.Size, Chunk: got.Chunk, Format: got.Format, Attempt: got.Attempt, Member: who, Generation: keep.Generation}, hostdrive.OK
}

// Renew keeps a sender's lease while the drive is on: turned off, an upload
// ends at its next word.
func (c driveCore) Renew(ctx context.Context, q hostdrive.AttemptAsk) (int64, hostdrive.Status) {
	keep, st := c.settings(ctx)
	if st != hostdrive.OK {
		return 0, st
	}
	return keep.Generation, c.status("renew", c.drive.Renew(ctx, q.Content, q.Attempt))
}

func (c driveCore) Commit(ctx context.Context, q hostdrive.CommitAsk) (hostdrive.File, hostdrive.Status) {
	if !c.on(ctx) {
		return hostdrive.File{}, hostdrive.Unavailable
	}
	if at := q.At; at != nil {
		f, made, err := c.drive.CommitAt(ctx, q.Content, q.Attempt, q.Key, q.KeyGen, coredrive.PutEnd{Path: at.Path, If: conditionsOf(at.If, at.Path, nil), Size: at.Size})
		if err != nil {
			return hostdrive.File{}, c.changeStatus("commit", err)
		}
		return hostdrive.File{ID: f.ID, Name: f.Name, Size: f.Size, Made: made}, hostdrive.OK
	}
	f, err := c.drive.Commit(ctx, q.Content, q.Attempt, q.Key, q.KeyGen)
	return hostdrive.File{ID: f.ID, Name: f.Name, Size: f.Size}, c.status("commit", err)
}

// Abort gives an upload up, the drive on or off: it frees what was reserved.
func (c driveCore) Abort(ctx context.Context, q hostdrive.AttemptAsk) hostdrive.Status {
	st := c.status("abort", c.drive.Abort(ctx, q.Content, q.Attempt))
	if st == hostdrive.OK && !c.on(ctx) {
		c.look(ctx) // the process was told to stop, and now a delete is owed
	}
	return st
}

func (c driveCore) look(ctx context.Context) {
	if c.turned != nil {
		c.turned(ctx)
	}
}

// expireMost is how long the core ends what is over before it answers a
// sweep. What is left then is ended by the next pass.
const expireMost = 2 * time.Second

func (c driveCore) Owed(ctx context.Context, q hostdrive.OwedAsk) (hostdrive.Owed, hostdrive.Status) {
	if q.Begin {
		short, cancel := context.WithTimeout(audit.WithActor(ctx, "autopanel"), expireMost)
		_, err := c.drive.Expire(short)
		cancel()
		if err != nil { // what is dead already can be swept all the same
			c.log.Error("drive: an upload whose time is over could not be ended", "err", err)
		}
	}
	keep, st := c.sweepable(ctx)
	if st != hostdrive.OK {
		return hostdrive.Owed{}, st
	}
	page, more, at, err := c.drive.Owed(ctx, q.After, q.AsOf)
	if err != nil {
		return hostdrive.Owed{}, c.status("owed", err)
	}
	out := hostdrive.Owed{More: more, Generation: keep.Generation, AsOf: at}
	for _, d := range page {
		out.Contents = append(out.Contents, hostdrive.Owing{ID: d.ID, Object: d.Object, Over: d.Over})
	}
	return out, hostdrive.OK
}

// Gone forgets a dead content. With the drive off, the last one stops the
// process.
func (c driveCore) Gone(ctx context.Context, content int64) hostdrive.Status {
	st := c.status("gone", c.drive.Gone(ctx, content))
	if st == hostdrive.OK {
		if wanted, err := driveWanted(ctx, c.sw, c.drive); err == nil && !wanted {
			c.look(ctx)
		}
	}
	return st
}

func (c driveCore) Unsent(ctx context.Context, objects []string) ([]string, hostdrive.Status) {
	names, err := c.drive.Unsent(ctx, objects)
	return names, c.status("unsent", err)
}

func (c driveCore) Unknown(ctx context.Context, objects []string) ([]string, hostdrive.Status) {
	names, err := c.drive.Unknown(ctx, objects)
	return names, c.status("unknown", err)
}

// Swept keeps what the process says a sweep found. Stopped is for a sweep of
// older settings: nothing of it is kept.
func (c driveCore) Swept(ctx context.Context, q hostdrive.Swept) hostdrive.Status {
	r := coredrive.Report{Whole: q.Whole, Why: q.Why, Failed: q.Failed}
	if l := q.Listing; l != nil {
		r.Strays = &coredrive.Strays{Unknown: l.Unknown, Names: l.Names, Others: l.Others}
	}
	err := c.keep.Swept(ctx, q.Generation, r)
	if errors.Is(err, coredrive.ErrLocked) || errors.Is(err, coredrive.ErrNoBucket) {
		return hostdrive.Unavailable
	}
	if errors.Is(err, coredrive.ErrOldReport) {
		return hostdrive.Stopped
	}
	return c.status("swept", err)
}

// Device is the device a request on the devices' host is from. A session
// opens nothing there, and a device nothing on the application's host: each
// asks another question, and each question names its host.
func (c driveCore) Device(ctx context.Context, q hostdrive.DeviceAsk) (hostdrive.Device, hostdrive.Status) {
	if c.api.appHostOf(hostgate.HostDevices) == "" || !c.on(ctx) {
		return hostdrive.Device{}, hostdrive.Unavailable
	}
	if _, _, ours := c.api.sentTo(hostgate.HostDevices, q.Authority); !ours || !c.api.reachable(hostgate.HostDevices, q.Client) {
		return hostdrive.Device{}, hostdrive.Forbidden
	}
	who, by, err := c.drive.SignIn(ctx, q.User, q.Secret)
	switch {
	case errors.Is(err, coredrive.ErrNotMember):
		return hostdrive.Device{}, hostdrive.SignIn
	case err != nil:
		return hostdrive.Device{}, c.status("a device's sign-in", err)
	}
	return hostdrive.Device{ID: by.Device, Member: who}, hostdrive.OK
}

// Look is what a device sees at a path.
func (c driveCore) Look(ctx context.Context, q hostdrive.LookAsk) (hostdrive.Look, hostdrive.Status) {
	v, st := c.Device(ctx, q.Device)
	if st != hostdrive.OK {
		return hostdrive.Look{}, st
	}
	l, err := c.drive.LookAt(ctx, v.Member, coredrive.Credential{Device: v.ID}, q.Path, q.List, q.After)
	if err != nil {
		return hostdrive.Look{}, c.deviceStatus("look", err)
	}
	spot := func(s coredrive.Spot) hostdrive.Spot {
		return hostdrive.Spot{Name: s.Name, Folder: s.Folder, Content: s.Content, Size: s.Size, Made: s.Made, Changed: s.Changed}
	}
	out := hostdrive.Look{Spot: spot(l.Spot), Next: l.Next}
	if l.Room != nil {
		out.Room, out.Used, out.Free = true, l.Room.Used, l.Room.Free
	}
	for _, n := range l.Nodes {
		out.Nodes = append(out.Nodes, spot(n))
	}
	// A page of long names is more than an answer holds: the rest is the next.
	if some := hostdrive.Fits(out.Nodes); len(some) < len(out.Nodes) {
		out.Nodes = some
		out.Next = coredrive.Fold(some[len(some)-1].Name)
	}
	return out, hostdrive.OK
}

// Get is a file a device reads.
func (c driveCore) Get(ctx context.Context, q hostdrive.GetAsk) (hostdrive.Source, hostdrive.Status) {
	v, st := c.Device(ctx, q.Device)
	if st != hostdrive.OK {
		return hostdrive.Source{}, st
	}
	keep, st := c.settings(ctx)
	if st != hostdrive.OK {
		return hostdrive.Source{}, st
	}
	var s coredrive.Source
	var changed int64
	var err error
	if by := (coredrive.Credential{Device: v.ID}); q.File != 0 {
		s, err = c.drive.Read(ctx, v.Member, by, q.File, q.Content)
	} else {
		s, changed, err = c.drive.ReadAt(ctx, v.Member, by, q.Path)
	}
	if err != nil {
		return hostdrive.Source{}, c.deviceStatus("get", err)
	}
	return hostdrive.Source{Name: s.Name, File: s.File, Changed: changed, Content: s.Content, Object: s.Object, Size: s.Size, Chunk: s.Chunk, Format: s.Format,
		Key: s.Key, KeyGen: s.KeyGen, Member: v.Member, Generation: keep.Generation}, hostdrive.OK
}

// Change is a change a device makes at a path.
func (c driveCore) Change(ctx context.Context, q hostdrive.ChangeAsk) (hostdrive.Changed, hostdrive.Status) {
	v, st := c.Device(ctx, q.Device)
	if st != hostdrive.OK {
		return hostdrive.Changed{}, st
	}
	by, when := coredrive.Credential{Device: v.ID}, conditionsOf(q.If, q.Path, q.To)
	var done hostdrive.Changed
	var err error
	switch q.Do {
	case hostdrive.ChangeMake:
		done.Made, err = true, c.drive.MakeAt(ctx, v.Member, by, q.Path, when)
	case hostdrive.ChangeTrash:
		err = c.drive.TrashAt(ctx, v.Member, by, q.Path, q.Alone, when)
	case hostdrive.ChangeMove:
		done.Made, err = c.drive.MoveTo(ctx, v.Member, by, q.Path, q.To, q.Overwrite, when)
	default:
		err = errors.New("no such change")
	}
	if err != nil {
		return hostdrive.Changed{}, c.changeStatus(q.Do, err)
	}
	return done, hostdrive.OK
}

// conditionsOf are a request's conditions, each with its path said.
func conditionsOf(c hostdrive.Conditions, path, to []string) coredrive.Conditions {
	marks := func(of []hostdrive.Marks) (out []coredrive.Marks) {
		for _, m := range of {
			at := path
			switch m.Of {
			case hostdrive.OfTo:
				at = to
			case hostdrive.OfOther:
				at = m.Path
			}
			out = append(out, coredrive.Marks{Path: at, Match: m.Match, Any: m.Any, None: m.None, NoneAny: m.NoneAny, Until: m.Until})
		}
		return out
	}
	return coredrive.Conditions{Must: marks(c.Must), Either: marks(c.Either)}
}

// Put begins a device's upload to a path.
func (c driveCore) Put(ctx context.Context, q hostdrive.PutAsk) (hostdrive.Claimed, hostdrive.Status) {
	v, st := c.Device(ctx, q.Device)
	if st != hostdrive.OK {
		return hostdrive.Claimed{}, st
	}
	keep, st := c.settings(ctx)
	if st != hostdrive.OK {
		return hostdrive.Claimed{}, st
	}
	got, err := c.drive.BeginAt(ctx, v.Member, coredrive.Credential{Device: v.ID}, q.Path, q.Size, conditionsOf(q.If, q.Path, nil))
	if err != nil {
		return hostdrive.Claimed{}, c.changeStatus("put", err)
	}
	return hostdrive.Claimed{Content: got.Content, Object: got.Object, Size: got.Size, Chunk: got.Chunk, Format: got.Format, Attempt: got.Attempt, Member: v.Member, Generation: keep.Generation}, hostdrive.OK
}

func (c driveCore) Grow(ctx context.Context, q hostdrive.GrowAsk) (int64, hostdrive.Status) {
	if !c.on(ctx) {
		return 0, hostdrive.Unavailable
	}
	room, err := c.drive.GrowAt(ctx, q.Content, q.Attempt, q.Size)
	if err != nil {
		return 0, c.changeStatus("grow", err)
	}
	return room, hostdrive.OK
}

// changeStatus is deviceStatus of a change that was refused.
func (c driveCore) changeStatus(what string, err error) hostdrive.Status {
	for _, is := range []struct {
		err error
		st  hostdrive.Status
	}{
		{coredrive.ErrNotYours, hostdrive.NotYours},
		{coredrive.ErrNameTaken, hostdrive.Taken},
		{coredrive.ErrCycle, hostdrive.InTheWay},
		{coredrive.ErrNoParent, hostdrive.NoParent},
		{coredrive.ErrCondition, hostdrive.Unmet},
		{coredrive.ErrBadName, hostdrive.BadName},
		{coredrive.ErrOtherDrive, hostdrive.OtherDrive},
		{coredrive.ErrTooDeep, hostdrive.Full},
		{coredrive.ErrFolderFull, hostdrive.Full},
		{coredrive.ErrTooManyNodes, hostdrive.Full},
		{coredrive.ErrQuotaFull, hostdrive.Full},
		{coredrive.ErrTooLarge, hostdrive.TooLarge},
		{coredrive.ErrBusy, hostdrive.Crowded},
	} {
		if errors.Is(err, is.err) {
			return is.st
		}
	}
	return c.deviceStatus(what, err)
}

// deviceStatus is status for a device: one that ended between two looks is
// asked to sign in, and what is in the trash is not there.
func (c driveCore) deviceStatus(what string, err error) hostdrive.Status {
	switch {
	case errors.Is(err, coredrive.ErrNotMember):
		return hostdrive.SignIn
	case errors.Is(err, coredrive.ErrTrashed):
		return hostdrive.NotFound
	}
	return c.status(what, err)
}

func (c driveCore) Read(ctx context.Context, q hostdrive.ReadAsk) (hostdrive.Source, hostdrive.Status) {
	who, session, st := c.signedIn(ctx, q.Request, false, http.MethodGet, http.MethodHead)
	if st != hostdrive.OK {
		return hostdrive.Source{}, st
	}
	keep, st := c.settings(ctx)
	if st != hostdrive.OK {
		return hostdrive.Source{}, st
	}
	s, err := c.drive.Read(ctx, who, coredrive.Credential{Session: session}, q.File, q.Content)
	if err != nil {
		return hostdrive.Source{}, c.status("read", err)
	}
	return hostdrive.Source{Name: s.Name, Content: s.Content, Object: s.Object, Size: s.Size, Chunk: s.Chunk, Format: s.Format, Key: s.Key, KeyGen: s.KeyGen, Member: who, Generation: keep.Generation}, hostdrive.OK
}
