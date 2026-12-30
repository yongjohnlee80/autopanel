package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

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

// settings are the bucket's while the drive is on: none for a drive that is
// off, and none before the vault is open.
func (c driveCore) settings(ctx context.Context) (coredrive.Settings, hostdrive.Status) {
	if !c.on(ctx) {
		return coredrive.Settings{}, hostdrive.Unavailable
	}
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
	s, st := c.settings(ctx)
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
	case errors.Is(err, coredrive.ErrStopped), errors.Is(err, coredrive.ErrBadKey):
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
	f, err := c.drive.Commit(ctx, q.Content, q.Attempt, q.Key, q.KeyGen)
	return hostdrive.File{ID: f.ID, Name: f.Name, Size: f.Size}, c.status("commit", err)
}

// Abort gives an upload up, the drive on or off: it frees what was reserved.
func (c driveCore) Abort(ctx context.Context, q hostdrive.AttemptAsk) hostdrive.Status {
	return c.status("abort", c.drive.Abort(ctx, q.Content, q.Attempt))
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
	s, err := c.drive.Read(ctx, who, session, q.File, q.Content)
	if err != nil {
		return hostdrive.Source{}, c.status("read", err)
	}
	return hostdrive.Source{Name: s.Name, Content: s.Content, Object: s.Object, Size: s.Size, Chunk: s.Chunk, Format: s.Format, Key: s.Key, KeyGen: s.KeyGen, Member: who, Generation: keep.Generation}, hostdrive.OK
}
