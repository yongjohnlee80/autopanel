package drive

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/yongjohnlee80/autopanel/core/drive/format"
)

// WHERE THE CONTENTS ARE KEPT — the bucket's settings and the drive's key,
// sealed in the vault. They are the core's to keep and the drive's process's
// to use: the core itself reaches no bucket. A bucket that is set is tried
// first, by the drive's own program (Prober).
//
// Decision: docs/decisions/drive.md#the-bucket-and-the-drives-key

// Bucket says where the contents are kept.
type Bucket struct {
	Endpoint  string `json:"endpoint"` // an https address; http on a literal loopback address alone
	Region    string `json:"region"`
	Name      string `json:"bucket"`
	PathStyle bool   `json:"path_style"` // the bucket is in the path, not a name under the endpoint's host
	KeyID     string `json:"key_id"`
}

// samePlace reports whether two settings are one bucket: all but the key.
func (b Bucket) samePlace(o Bucket) bool {
	b.KeyID, o.KeyID = "", ""
	return b == o
}

// Settings are what the drive's process is given: the bucket, its secret,
// and every generation of the drive's key. Generation rises at every set, so
// a process that holds older ones knows to ask again.
type Settings struct {
	Bucket
	Secret     string `json:"secret"`
	Generation int64  `json:"generation"`
	KeyGen     int    `json:"key_gen"` // the drive's key that wraps new contents
	Key        []byte `json:"-"`       // that key: a secret of its own in the vault
}

// Vault keeps the drive's secrets, sealed. ErrLocked while it is locked, and
// ErrNoSecret for a name it does not hold.
type Vault interface {
	Put(ctx context.Context, name string, value []byte) error
	Get(ctx context.Context, name string) ([]byte, error)
}

// Prober tries a bucket before it is kept: it writes, measures, reads and
// removes one small object there, whose name no content can have.
type Prober interface {
	Probe(ctx context.Context, s Settings) error
}

var (
	ErrLocked      = errors.New("drive: the vault is locked")
	ErrNoSecret    = errors.New("drive: no such secret")
	ErrNoBucket    = errors.New("drive: no bucket is set")
	ErrBadBucket   = errors.New("drive: the bucket's settings")
	ErrBucketInUse = errors.New("drive: the bucket holds contents")
	ErrBucketOn    = errors.New("drive: the drive is on")
	ErrProbe       = errors.New("drive: the bucket could not be used")
	ErrNotAsKept   = errors.New("drive: not the bucket that is set, or not what it is owed")
	ErrOldReport   = errors.New("drive: a sweep's word of older settings")
)

const (
	bucketSecret = "drive/bucket"
	keySecret    = "drive/key/" // and its generation
	firstKey     = 1
)

// Buckets keeps the settings.
type Buckets struct {
	vault Vault
	store Store
	probe Prober
	sw    Switch

	mu sync.Mutex // one set at a time: a set reads, tries and then writes
	// door is held to read by a begin, from its look at the switch until its
	// row is committed, and to write by a turn of the switch and by the last
	// look and the write of a set. So a bucket is left only while the drive
	// is off, no content has a row and no begin is under way, and it stays
	// so until the new one is kept. The try of a bucket is outside it. One
	// core holds the store at a time, so a lock in its memory is enough.
	door sync.RWMutex

	found finds // what the sweeps said of the bucket
	taken func(ctx context.Context, b Bucket) (bool, error)
}

// SetTaken has Set refuse a bucket that something else of AutoPanel's uses.
// Set once, before the verbs are served.
func (b *Buckets) SetTaken(taken func(ctx context.Context, b Bucket) (bool, error)) { b.taken = taken }

// NewBuckets keeps the bucket's settings in vault.
func NewBuckets(vault Vault, store Store, probe Prober, sw Switch) *Buckets {
	return &Buckets{vault: vault, store: store, probe: probe, sw: sw}
}

// Settings are the settings as they are now: ErrNoBucket when none are set.
func (b *Buckets) Settings(ctx context.Context) (Settings, error) {
	raw, err := b.vault.Get(ctx, bucketSecret)
	switch {
	case errors.Is(err, ErrNoSecret):
		return Settings{}, ErrNoBucket
	case err != nil:
		return Settings{}, err
	}
	var s Settings
	if err := json.Unmarshal(raw, &s); err != nil {
		return Settings{}, errors.New("drive: the bucket's settings can't be read") // never what they hold
	}
	if s.Key, err = b.vault.Get(ctx, keySecret+strconv.Itoa(s.KeyGen)); err != nil {
		return Settings{}, err
	}
	return s, nil
}

// Set keeps a new bucket, or a new key for the one there is. Nothing is
// kept before the bucket was tried.
//
// While any content has a row, in any state, only the key changes: the
// contents are in the bucket that is set, and an upload under way has parts
// there. Another place needs the drive off too. The look is made again
// after the try, and nothing can begin or turn the drive on between that
// look and the write (door).
func (b *Buckets) Set(ctx context.Context, next Bucket, secret string) (Bucket, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	next, err := checked(next, secret)
	if err != nil {
		return Bucket{}, err
	}
	if b.taken != nil {
		if taken, err := b.taken(ctx, next); err != nil {
			return Bucket{}, err
		} else if taken {
			return Bucket{}, bad("the backups are in this bucket: losing it would lose both")
		}
	}
	now, err := b.Settings(ctx)
	none := errors.Is(err, ErrNoBucket)
	if err != nil && !none {
		return Bucket{}, err
	}
	moves := !none && !next.samePlace(now.Bucket)
	if moves {
		if err := b.free(ctx); err != nil {
			return Bucket{}, err
		}
	}
	s := Settings{Bucket: next, Secret: secret, Generation: now.Generation + 1, KeyGen: now.KeyGen, Key: now.Key}
	if none {
		if s.KeyGen, s.Key, err = b.firstKey(ctx); err != nil {
			return Bucket{}, err
		}
	}
	if err := b.probe.Probe(ctx, s); err != nil {
		return Bucket{}, err
	}
	b.door.Lock()
	defer b.door.Unlock()
	if moves {
		if err := b.free(ctx); err != nil {
			return Bucket{}, err
		}
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return Bucket{}, err
	}
	if err := b.vault.Put(ctx, bucketSecret, raw); err != nil {
		return next, err
	}
	if moves {
		b.forget() // also when the bucket before is set again some day
	}
	return next, nil
}

// Leaving names the bucket an administrator gives up on, and how many deletes
// they were told it is owed.
type Leaving struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Name      string `json:"bucket"`
	PathStyle bool   `json:"path_style"`
	Owed      int64  `json:"owed"`
}

func (p Leaving) place() Bucket {
	return Bucket{Endpoint: p.Endpoint, Region: p.Region, Name: p.Name, PathStyle: p.PathStyle}
}

// placed is the place in the audit log's words. It has no key.
func (p Leaving) placed() string {
	how := "a name under the host"
	if p.PathStyle {
		how = "in the path"
	}
	return "endpoint " + p.Endpoint + ", region " + p.Region + ", " + how
}

// Kept is the bucket that is set and how many deletes it is owed, both of one
// moment between two sets.
func (b *Buckets) Kept(ctx context.Context) (Bucket, int64, error) {
	b.door.RLock()
	defer b.door.RUnlock()
	s, err := b.Settings(ctx)
	if err != nil {
		return Bucket{}, 0, err
	}
	owed, err := b.store.DeadCount(ctx)
	return s.Bucket, owed, err
}

// Leave forgets what the bucket is owed, so that another can be set when this
// one can't be reached any more. It is no word that anything is gone: the
// objects and the unfinished uploads stay there, where nothing of the drive's
// will remove them.
//
// The drive is off, and no content is left but dead ones. halt stops the
// drive's process first, so that no sweep is under way, and nothing starts it
// before what halt answers is called. The bucket and the
// count are then compared again, and the rows go with the audit log's entry in
// one transaction. While that runs no bucket is set, no upload begins and the
// drive can't be turned on (mu, door).
func (b *Buckets) Leave(ctx context.Context, p Leaving, halt func(ctx context.Context) (release func(), err error)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.leavable(ctx, p); err != nil {
		return err
	}
	if halt != nil {
		release, err := halt(ctx)
		if err != nil {
			return err
		}
		defer release()
	}
	b.door.Lock()
	defer b.door.Unlock()
	if err := b.leavable(ctx, p); err != nil {
		return err
	}
	dead, others, err := b.store.ForgetDead(ctx, p.Owed, "drive.bucket.leave", "bucket "+p.Name, p.placed()+", "+strconv.FormatInt(p.Owed, 10)+" deletes given up")
	switch {
	case err != nil:
		return err
	case others:
		return ErrBucketInUse
	case dead != p.Owed:
		return ErrNotAsKept
	}
	b.forget()
	return nil
}

func (b *Buckets) leavable(ctx context.Context, p Leaving) error {
	now, err := b.Settings(ctx)
	if err != nil {
		return err
	}
	on, err := b.sw.On(ctx)
	if err != nil {
		return err
	}
	if on {
		return ErrBucketOn
	}
	if !p.place().samePlace(now.Bucket) {
		return ErrNotAsKept
	}
	switch living, err := b.store.Living(ctx); {
	case err != nil:
		return err
	case living:
		return ErrBucketInUse
	}
	dead, err := b.store.DeadCount(ctx)
	if err == nil && (p.Owed != dead || dead == 0) {
		err = ErrNotAsKept
	}
	return err
}

// free reports, as an error, why the bucket can't be left: the drive is on,
// or a content has a row.
func (b *Buckets) free(ctx context.Context) error {
	on, err := b.sw.On(ctx)
	if err != nil {
		return err
	}
	if on {
		return ErrBucketOn
	}
	held, err := b.store.AnyContent(ctx)
	if err == nil && held {
		err = ErrBucketInUse
	}
	return err
}

// firstKey is the drive's key, made once and never made again: one that a
// set left behind when it was refused is the one the next set takes. It is
// kept before the settings that name it.
func (b *Buckets) firstKey(ctx context.Context) (int, []byte, error) {
	name := keySecret + strconv.Itoa(firstKey)
	key, err := b.vault.Get(ctx, name)
	if errors.Is(err, ErrNoSecret) {
		key = make([]byte, format.KeySize)
		if _, err := rand.Read(key); err != nil {
			return 0, nil, err
		}
		err = b.vault.Put(ctx, name, key)
	}
	return firstKey, key, err
}

// bad is ErrBadBucket saying which setting.
type bad string

func (b bad) Error() string        { return ErrBadBucket.Error() + ": " + string(b) }
func (b bad) Unwrap() error        { return ErrBadBucket }
func (b bad) PublicDetail() string { return string(b) }

// checked is a bucket's settings as they are kept, or why they can't be.
//
// Contents are encrypted either way, but a request read on its way could be
// sent again. So the address is https, except on this host itself, where a
// tunnel to another machine ends: and there it is an address and not a name,
// which could come to mean another host.
func checked(b Bucket, secret string) (Bucket, error) {
	u, err := url.Parse(strings.TrimSpace(b.Endpoint))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return Bucket{}, bad("the endpoint is https:// and a host, with a port if it has one")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	local := err == nil && ip.IsLoopback()
	switch {
	case u.Scheme != "https" && !(u.Scheme == "http" && local):
		return Bucket{}, bad("the endpoint must be https; http is taken only for a loopback address, such as http://127.0.0.1:3900")
	case err == nil && !b.PathStyle:
		return Bucket{}, bad("an endpoint that is an address needs path_style")
	}
	b.Endpoint = u.Scheme + "://" + strings.ToLower(u.Host)
	for _, f := range [][2]string{{"region", b.Region}, {"bucket", b.Name}, {"key_id", b.KeyID}, {"secret", secret}} {
		what, v := f[0], f[1]
		if v == "" || len(v) > 255 || strings.ContainsFunc(v, func(r rune) bool { return r <= ' ' || r > '~' }) {
			return Bucket{}, bad(what + " is 1 to 255 printable characters with no space")
		}
	}
	if strings.ContainsAny(b.Name, "/?#%\\:@") {
		return Bucket{}, bad("bucket is a bucket's name, with no address in it")
	}
	return b, nil
}
