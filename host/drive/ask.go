// Package drive is the drive's process and the socket it asks the core on.
// The process moves and encrypts bytes. It decides no right and no content's
// fate: for every request it asks the core, which holds the store and the
// vault and never sees a file's bytes.
//
// Decision: docs/decisions/drive.md#the-drives-process
package drive

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"
)

// THE CORE'S SOCKET — one question and one answer a connection, each one
// line of JSON of at most AskMessage bytes, within AskTime. The core answers
// at most AskInFlight at once; one more is told it is busy. The socket is
// the drive's process's alone (peercred), speaks nothing else, and reaches
// no verb.

const (
	AskMessage  = 16 << 10
	AskTime     = 5 * time.Second
	AskInFlight = 16
)

// Request is a browser's request as it came: what the core checks a session,
// an origin and a second token from. The process reads none of it.
type Request struct {
	Method    string `json:"method"`
	Authority string `json:"authority"` // the host the request was sent to, with its port if it had one
	Client    string `json:"client"`    // the address the gate named
	Session   string `json:"session"`   // the session cookie's value
	CSRF      string `json:"csrf"`
	Origin    string `json:"origin"`
	FetchSite string `json:"fetch_site"`
	ID        string `json:"id"` // the request's, for the log
}

// The questions. Exactly one is asked on a connection.
type (
	// ClaimAsk gives a ticket's content to the sender that asks.
	ClaimAsk struct {
		Request Request `json:"request"`
		Ticket  string  `json:"ticket"`
	}
	// AttemptAsk is a word about a content by its one sender: a renewal, or
	// an upload given up.
	AttemptAsk struct {
		Content int64  `json:"content"`
		Attempt []byte `json:"attempt"`
	}
	// CommitAsk says that the object is whole in the bucket, and hands over
	// its wrapped key.
	CommitAsk struct {
		AttemptAsk
		Key    []byte  `json:"key"`
		KeyGen int     `json:"key_gen"`
		At     *PutEnd `json:"at,omitempty"` // of an upload to a path
	}
	// ReadAsk is a download: Content is 0 at first, and the content that is
	// being sent when the question is asked again.
	ReadAsk struct {
		Request Request `json:"request"`
		File    int64   `json:"file"`
		Content int64   `json:"content,omitempty"`
	}
	// OwedAsk is for the dead contents, by ID after the one given. Begin is
	// the first question of a sweep: the core ends what is over before it
	// answers.
	OwedAsk struct {
		After int64 `json:"after"`
		Begin bool  `json:"begin,omitempty"`
		AsOf  int64 `json:"as_of,omitempty"` // the first answer's, for every later page
	}
	// Swept is what one sweep found: no question, and only its status is
	// answered: OK when it was kept, Stopped when the settings are others now. Whole is that every dead content was looked at and nothing
	// failed; Why the reason of what did, one of the words below.
	Swept struct {
		Generation int64    `json:"generation"` // the settings' it swept with
		Whole      bool     `json:"whole,omitempty"`
		Why        string   `json:"why,omitempty"`
		Failed     int      `json:"failed,omitempty"`
		Listing    *Listing `json:"listing,omitempty"` // of a whole list of the objects, when one was made
	}
	// Listing is what a list of every object found.
	Listing struct {
		Unknown int      `json:"unknown"` // objects no content has
		Names   []string `json:"names"`   // some of them
		Others  int      `json:"others"`  // objects that are not the drive's
	}
	// NamesAsk is about objects' names, at most a hundred.
	NamesAsk struct {
		Objects []string `json:"objects"`
	}
)

// Why a sweep did not do all it was to do. The bucket's own words are for the
// log.
const (
	WhyKeepsOld = "keeps_old"
	WhyBucket   = "bucket"
	WhyCore     = "core"
	WhyTime     = "time"
)

// Status is how the core answered.
type Status string

const (
	OK          Status = "ok"
	Unavailable Status = "unavailable" // the drive is off, the vault is locked, no bucket is set, or the core failed: 503
	SignIn      Status = "sign_in"     // no live session: 401
	Forbidden   Status = "forbidden"   // not this host's own page, or a passphrase to change first: 403
	NotFound    Status = "not_found"   // no such file, or one the caller may not know of: 404
	Trashed     Status = "trashed"     // the caller's own file, in the trash: 409
	NoUpload    Status = "no_upload"   // a ticket that is good for nothing: 404
	Stopped     Status = "stopped"     // the upload is over: its sender stops

	// Of a change by path.
	NotYours   Status = "not_yours"   // no right to, or a device that only reads: 403
	Taken      Status = "taken"       // something of that name is there: 405 for a folder to make, else 409
	InTheWay   Status = "in_the_way"  // a folder where a file would go, or a folder inside itself: 409
	NoParent   Status = "no_parent"   // no folder to put it in: 409
	Unmet      Status = "unmet"       // a condition of the request's does not hold: 412
	Full       Status = "full"        // no room: 507
	TooLarge   Status = "too_large"   // more than a file may be: 413
	Crowded    Status = "crowded"     // the member has as many uploads as there may be at once: asked again, then 503
	BadName    Status = "bad_name"    // 400
	OtherDrive Status = "other_drive" // it would leave its owner's drive: 502

	statusBusy Status = "busy" // too many questions at once: asked again, never an answer
)

// Claimed is a content its sender may send.
type Claimed struct {
	Content int64  `json:"content"`
	Object  string `json:"object"`
	Size    int64  `json:"size"`
	Chunk   int    `json:"chunk"`
	Format  int    `json:"format"`
	Attempt []byte `json:"attempt"`
	Member  int64  `json:"member"` // whose transfer it is, for the count of transfers at once
	// Generation is the settings' now: a process that holds older ones asks
	// for them before it touches the bucket.
	Generation int64 `json:"generation"`
}

// File is the file a commit made.
type File struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Made bool   `json:"made,omitempty"` // of an upload to a path: no file was there
}

// Source is a file's content, for a download.
type Source struct {
	Name    string `json:"name"`
	File    int64  `json:"file,omitempty"`    // of Get: what the question is asked again by
	Changed int64  `json:"changed,omitempty"` // of Get: when the file was
	Content int64  `json:"content"`
	Object  string `json:"object"`
	Size    int64  `json:"size"`
	Chunk   int    `json:"chunk"`
	Format  int    `json:"format"`
	Key     []byte `json:"key"`
	KeyGen  int    `json:"key_gen"`
	Member  int64  `json:"member"`

	Generation int64 `json:"generation"`
}

// Owing is a dead content, whose object and parts are owed a delete.
type Owing struct {
	ID     int64  `json:"id"`
	Object string `json:"object"`
	Over   bool   `json:"over,omitempty"` // its grace was over at the answer's AsOf
}

// Owed is a page of them.
type Owed struct {
	Contents   []Owing `json:"contents"`
	More       bool    `json:"more,omitempty"`
	Generation int64   `json:"generation"` // the settings', as in Claimed
	AsOf       int64   `json:"as_of"`      // by the core's clock
}

// Settings are the bucket and the drive's key. They are kept in memory and
// written nowhere.
type Settings struct {
	Generation int64  `json:"generation"`
	Endpoint   string `json:"endpoint"`
	Region     string `json:"region"`
	Bucket     string `json:"bucket"`
	PathStyle  bool   `json:"path_style"`
	KeyID      string `json:"key_id"`
	Secret     string `json:"secret"`
	KeyGen     int    `json:"key_gen"` // the generation of Key, which wraps new contents' keys
	Key        []byte `json:"key"`
}

// Core is what the socket asks.
type Core interface {
	Settings(ctx context.Context) (Settings, Status)
	Claim(ctx context.Context, q ClaimAsk) (Claimed, Status)
	// Renew answers the settings' generation too: a long upload learns of a
	// new key while it runs.
	Renew(ctx context.Context, q AttemptAsk) (generation int64, _ Status)
	Commit(ctx context.Context, q CommitAsk) (File, Status)
	Abort(ctx context.Context, q AttemptAsk) Status
	Read(ctx context.Context, q ReadAsk) (Source, Status)
	// Device is the device a request on the devices' host is from: SignIn
	// for credentials that are none's, whatever is wrong with them.
	Device(ctx context.Context, q DeviceAsk) (Device, Status)
	// Look is what a device sees at a path, and a page of it; Get a file it
	// reads there. Each asks the device's credentials again.
	Look(ctx context.Context, q LookAsk) (Look, Status)
	Get(ctx context.Context, q GetAsk) (Source, Status)
	// Change is a folder made, or what is at a path trashed or moved, whole or
	// not at all.
	Change(ctx context.Context, q ChangeAsk) (Changed, Status)
	// Put begins an upload to a path, and gives it to its sender. Grow is room
	// for one that did not say its size, and answers what is reserved.
	Put(ctx context.Context, q PutAsk) (Claimed, Status)
	Grow(ctx context.Context, q GrowAsk) (room int64, _ Status)

	// The sweep's. Owed are the dead; Gone says that the bucket holds nothing
	// of one. Of the names given, Unsent are those no content being sent has,
	// and Unknown those no content has at all.
	Owed(ctx context.Context, q OwedAsk) (Owed, Status)
	Gone(ctx context.Context, content int64) Status
	Unsent(ctx context.Context, objects []string) ([]string, Status)
	Unknown(ctx context.Context, objects []string) ([]string, Status)
	Swept(ctx context.Context, q Swept) Status
}

// question is one line on the socket.
type question struct {
	Settings *struct{}   `json:"settings,omitempty"`
	Claim    *ClaimAsk   `json:"claim,omitempty"`
	Renew    *AttemptAsk `json:"renew,omitempty"`
	Commit   *CommitAsk  `json:"commit,omitempty"`
	Abort    *AttemptAsk `json:"abort,omitempty"`
	Read     *ReadAsk    `json:"read,omitempty"`
	Device   *DeviceAsk  `json:"device,omitempty"`
	Look     *LookAsk    `json:"look,omitempty"`
	Get      *GetAsk     `json:"get,omitempty"`
	Change   *ChangeAsk  `json:"change,omitempty"`
	Put      *PutAsk     `json:"put,omitempty"`
	Grow     *GrowAsk    `json:"grow,omitempty"`
	Owed     *OwedAsk    `json:"owed,omitempty"`
	Gone     *int64      `json:"gone,omitempty"`
	Unsent   *NamesAsk   `json:"unsent,omitempty"`
	Unknown  *NamesAsk   `json:"unknown,omitempty"`
	Swept    *Swept      `json:"swept,omitempty"`
}

func (q question) asked() (n int) {
	for _, is := range []bool{q.Settings != nil, q.Claim != nil, q.Renew != nil, q.Commit != nil, q.Abort != nil, q.Read != nil, q.Device != nil, q.Look != nil, q.Get != nil, q.Change != nil, q.Put != nil, q.Grow != nil,
		q.Owed != nil, q.Gone != nil, q.Unsent != nil, q.Unknown != nil, q.Swept != nil} {
		if is {
			n++
		}
	}
	return n
}

// answer is the line that answers it. What it carries beside the status is
// there only when the status is OK.
type answer struct {
	Status Status   `json:"status"`
	Claim  *Claimed `json:"claim,omitempty"`
	File   *File    `json:"file,omitempty"`
	Read   *Source  `json:"read,omitempty"`
	Device *Device  `json:"device,omitempty"`
	Look   *Look    `json:"look,omitempty"`
	Change *Changed `json:"change,omitempty"`
	Owed   *Owed    `json:"owed,omitempty"`
	Names  []string `json:"names,omitempty"` // of Unsent and Unknown; none is an answer

	Settings   *Settings `json:"settings,omitempty"`
	Generation int64     `json:"generation,omitempty"` // a renewal's
	Room       int64     `json:"room,omitempty"`       // of Grow
}

// ServeCore answers the drive's process on l from core until l closes. A
// peer that is not allowed is the listener's to refuse (peercred).
func ServeCore(l net.Listener, core Core) error {
	slots := make(chan struct{}, AskInFlight)
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go func() {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(AskTime))
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				_ = json.NewEncoder(c).Encode(answer{Status: statusBusy})
				return
			}
			line, err := readLine(c)
			var q question
			if err != nil || json.Unmarshal(line, &q) != nil || q.asked() != 1 {
				return // no question, or two: no answer
			}
			ctx, cancel := context.WithTimeout(context.Background(), AskTime)
			defer cancel()
			if said, err := oneLine(answered(ctx, core, q)); err == nil {
				_, _ = c.Write(said)
			}
		}()
	}
}

func answered(ctx context.Context, core Core, q question) (a answer) {
	switch {
	case q.Settings != nil:
		var s Settings
		if s, a.Status = core.Settings(ctx); a.Status == OK {
			a.Settings = &s
		}
	case q.Claim != nil:
		var c Claimed
		if c, a.Status = core.Claim(ctx, *q.Claim); a.Status == OK {
			a.Claim = &c
		}
	case q.Renew != nil:
		a.Generation, a.Status = core.Renew(ctx, *q.Renew)
	case q.Commit != nil:
		var f File
		if f, a.Status = core.Commit(ctx, *q.Commit); a.Status == OK {
			a.File = &f
		}
	case q.Abort != nil:
		a.Status = core.Abort(ctx, *q.Abort)
	case q.Read != nil:
		var s Source
		if s, a.Status = core.Read(ctx, *q.Read); a.Status == OK {
			a.Read = &s
		}
	case q.Device != nil:
		var d Device
		if d, a.Status = core.Device(ctx, *q.Device); a.Status == OK {
			a.Device = &d
		}
	case q.Look != nil:
		var l Look
		if l, a.Status = core.Look(ctx, *q.Look); a.Status == OK {
			a.Look = &l
		}
	case q.Get != nil:
		var s Source
		if s, a.Status = core.Get(ctx, *q.Get); a.Status == OK {
			a.Read = &s
		}
	case q.Change != nil:
		var c Changed
		if c, a.Status = core.Change(ctx, *q.Change); a.Status == OK {
			a.Change = &c
		}
	case q.Put != nil:
		var c Claimed
		if c, a.Status = core.Put(ctx, *q.Put); a.Status == OK {
			a.Claim = &c
		}
	case q.Grow != nil:
		a.Room, a.Status = core.Grow(ctx, *q.Grow)
	case q.Owed != nil:
		var o Owed
		if o, a.Status = core.Owed(ctx, *q.Owed); a.Status == OK {
			a.Owed = &o
		}
	case q.Gone != nil:
		a.Status = core.Gone(ctx, *q.Gone)
	case q.Unsent != nil:
		a.Names, a.Status = core.Unsent(ctx, q.Unsent.Objects)
	case q.Unknown != nil:
		a.Names, a.Status = core.Unknown(ctx, q.Unknown.Objects)
	case q.Swept != nil:
		a.Status = core.Swept(ctx, *q.Swept)
	}
	return a
}

// errTooLong is a question or an answer that is more than a line may be.
var errTooLong = errors.New("drive: a message too long")

// oneLine is v as a line of the socket. A name is written as it is, not with
// its "&" and "<" made six bytes each: a path of the longest names fits.
func oneLine(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	if b.Len() > AskMessage {
		return nil, errTooLong
	}
	return b.Bytes(), nil
}

// Fits is as much of nodes, from the first, as one answer holds.
func Fits(nodes []Spot) []Spot {
	left := AskMessage - 4<<10 // what else is in the line
	for i, n := range nodes {
		line, err := oneLine(n)
		if left -= len(line); err != nil || left < 0 {
			return nodes[:i]
		}
	}
	return nodes
}

// readLine is one line of at most AskMessage bytes.
func readLine(r io.Reader) ([]byte, error) {
	line, err := bufio.NewReader(io.LimitReader(r, AskMessage+1)).ReadBytes('\n')
	if err == nil && len(line) > AskMessage {
		err = errTooLong
	}
	return line, err
}

// ErrCoreDown is the core not answering. No answer is never a yes, and it is
// not a no either: a commit that got none may have been made, and is said
// again.
var ErrCoreDown = errors.New("drive: the core does not answer")

// Client asks the core at a socket.
type Client struct{ sock string }

// NewClient asks the core at sock.
func NewClient(sock string) Client { return Client{sock} }

// ask sends one question and reads its answer. Any failure, and an answer
// that lacks what its status promises, is ErrCoreDown.
func (k Client) ask(ctx context.Context, q question) (a answer, err error) {
	line, err := oneLine(q)
	if err != nil {
		return answer{}, ErrCoreDown
	}
	ctx, cancel := context.WithTimeout(ctx, AskTime)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", k.sock)
	if err != nil {
		return answer{}, ErrCoreDown
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	if _, err := c.Write(line); err != nil {
		return answer{}, ErrCoreDown
	}
	got, err := readLine(c)
	if err != nil || json.Unmarshal(got, &a) != nil || a.Status == "" || a.Status == statusBusy ||
		a.Status == OK && (q.Settings != nil && a.Settings == nil || (q.Claim != nil || q.Put != nil) && a.Claim == nil || q.Commit != nil && a.File == nil || q.Read != nil && a.Read == nil || q.Device != nil && a.Device == nil || q.Look != nil && a.Look == nil || q.Get != nil && a.Read == nil || q.Change != nil && a.Change == nil || q.Owed != nil && a.Owed == nil) {
		return answer{}, ErrCoreDown
	}
	return a, nil
}

// Settings and the rest ask the core. An error is ErrCoreDown and nothing else; a refusal is a status.
func (k Client) Settings(ctx context.Context) (Settings, Status, error) {
	a, err := k.ask(ctx, question{Settings: &struct{}{}})
	if err != nil || a.Status != OK {
		return Settings{}, a.Status, err
	}
	return *a.Settings, OK, nil
}

func (k Client) Claim(ctx context.Context, q ClaimAsk) (Claimed, Status, error) {
	a, err := k.ask(ctx, question{Claim: &q})
	if err != nil || a.Status != OK {
		return Claimed{}, a.Status, err
	}
	return *a.Claim, OK, nil
}

func (k Client) Renew(ctx context.Context, q AttemptAsk) (generation int64, _ Status, _ error) {
	a, err := k.ask(ctx, question{Renew: &q})
	return a.Generation, a.Status, err
}

func (k Client) Commit(ctx context.Context, q CommitAsk) (File, Status, error) {
	a, err := k.ask(ctx, question{Commit: &q})
	if err != nil || a.Status != OK {
		return File{}, a.Status, err
	}
	return *a.File, OK, nil
}

func (k Client) Abort(ctx context.Context, q AttemptAsk) (Status, error) {
	a, err := k.ask(ctx, question{Abort: &q})
	return a.Status, err
}

func (k Client) Read(ctx context.Context, q ReadAsk) (Source, Status, error) {
	a, err := k.ask(ctx, question{Read: &q})
	if err != nil || a.Status != OK {
		return Source{}, a.Status, err
	}
	return *a.Read, OK, nil
}

func (k Client) Device(ctx context.Context, q DeviceAsk) (Device, Status, error) {
	a, err := k.ask(ctx, question{Device: &q})
	if err != nil || a.Status != OK {
		return Device{}, a.Status, err
	}
	return *a.Device, OK, nil
}

func (k Client) Look(ctx context.Context, q LookAsk) (Look, Status, error) {
	a, err := k.ask(ctx, question{Look: &q})
	if err != nil || a.Status != OK {
		return Look{}, a.Status, err
	}
	return *a.Look, OK, nil
}

func (k Client) Get(ctx context.Context, q GetAsk) (Source, Status, error) {
	a, err := k.ask(ctx, question{Get: &q})
	if err != nil || a.Status != OK {
		return Source{}, a.Status, err
	}
	return *a.Read, OK, nil
}

func (k Client) Owed(ctx context.Context, q OwedAsk) (Owed, Status, error) {
	a, err := k.ask(ctx, question{Owed: &q})
	if err != nil || a.Status != OK {
		return Owed{}, a.Status, err
	}
	return *a.Owed, OK, nil
}

func (k Client) Gone(ctx context.Context, content int64) (Status, error) {
	a, err := k.ask(ctx, question{Gone: &content})
	return a.Status, err
}

func (k Client) Unsent(ctx context.Context, objects []string) ([]string, Status, error) {
	a, err := k.ask(ctx, question{Unsent: &NamesAsk{objects}})
	return a.Names, a.Status, err
}

func (k Client) Unknown(ctx context.Context, objects []string) ([]string, Status, error) {
	a, err := k.ask(ctx, question{Unknown: &NamesAsk{objects}})
	return a.Names, a.Status, err
}

func (k Client) Swept(ctx context.Context, q Swept) (Status, error) {
	a, err := k.ask(ctx, question{Swept: &q})
	return a.Status, err
}
