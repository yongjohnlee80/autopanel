package webmail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	coremail "github.com/yongjohnlee80/autopanel/core/mail"
	"github.com/yongjohnlee80/autopanel/core/mail/provider"
	coresite "github.com/yongjohnlee80/autopanel/core/site"
)

// THE PROCESS — it answers the gate on a unix socket. An operation is a POST
// of JSON; a message's HTML, a file in it and the message as received are a
// GET, since a frame and a download carry no header. For each request it asks
// the core whose mailbox it is, uses what it is handed for that request, and
// drops it. Nothing in a request names an account.

// Prefix is where the mail page's calls are, under the application's host.
const Prefix = "/v1/mail/"

const (
	// sessionCookie is the browser login's cookie, passed to the core unread.
	sessionCookie = "__Host-ap_session"

	maxBody  = 16 << 10  // an operation's JSON
	maxDraft = 256 << 10 // and a draft's, which carries its text
	maxQuery = 256       // bytes of a search
	maxFile  = 50 << 20  // a download: the mail server's own limit for a message
	piece    = 32 << 10  // written to the browser at once
)

// framePolicy is a message's HTML's: it can run nothing, load nothing and
// send nothing, and only this host's page may frame it. A link opens a tab.
const framePolicy = "sandbox allow-popups allow-popups-to-escape-sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:; " +
	"frame-ancestors 'self'; base-uri 'none'; form-action 'none'"

// Limits are what a session, and all of them, may ask.
type Limits struct {
	Minute    int // requests a minute a session
	Hour      int // messages sent an hour a mailbox
	Each, All int // transfers at once, a session's and in all
	Calls     int // operations at once in all: each may hold an answer of the mail server's
	// Waiting are the bytes of answers that are ready and not taken yet, a
	// session's and in all.
	Waiting, WaitingAll int
	Stall               time.Duration // a transfer in which no byte moved
}

// DefaultLimits are what the unit's memory carries.
func DefaultLimits() Limits {
	return Limits{Minute: 120, Hour: 30, Each: 2, All: 8, Calls: 3, Waiting: 4 << 20, WaitingAll: 12 << 20, Stall: 30 * time.Second}
}

// Server is the process.
type Server struct {
	core   Core
	open   func(Answer) provider.Mailbox
	limits Limits
	log    *slog.Logger
	calls  chan struct{}
	now    func() time.Time

	mu     sync.Mutex
	minute int64 // the minute asked counts
	asked  map[session]int
	moving map[session]int
	all    int
	held   map[session]int        // the bytes of each session's answers that wait
	heldBy int                    // and of all
	sends  map[string]bool        // the mailboxes a message is being sent of
	sent   map[string][]time.Time // and when each sent, in the last hour
}

// session is what a session is counted by: its cookie's hash, never the
// cookie.
type session [sha256.Size]byte

// NewServer answers with the mailboxes open makes of the core's answers.
func NewServer(core Core, open func(Answer) provider.Mailbox, limits Limits, log *slog.Logger) *Server {
	return &Server{core: core, open: open, limits: limits, log: log, calls: make(chan struct{}, limits.Calls), now: time.Now, asked: map[session]int{}, moving: map[session]int{}, held: map[session]int{}, sends: map[string]bool{}, sent: map[string][]time.Time{}}
}

// Serve answers on l until ctx ends.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
		ErrorLog: slog.NewLogLogger(s.log.Handler(), slog.LevelDebug)}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		<-ctx.Done()
		last, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv.Shutdown(last) != nil {
			_ = srv.Close()
		}
	}()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-ended
	return nil
}

// counted takes one of a session's requests of this minute.
func (s *Server) counted(who session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now := s.now().Unix() / 60; now != s.minute {
		s.minute, s.asked = now, map[session]int{}
	}
	s.asked[who]++
	return s.asked[who] <= s.limits.Minute
}

func (s *Server) take(who session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.all >= s.limits.All || s.moving[who] >= s.limits.Each {
		return false
	}
	s.all++
	s.moving[who]++
	return true
}

func (s *Server) give(who session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all--
	if s.moving[who]--; s.moving[who] == 0 {
		delete(s.moving, who)
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")

	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), Prefix)
	if !ok {
		notFound(w)
		return
	}
	op := s.operation(rest)
	if op != nil || rest == "upload" {
		if r.Method != http.MethodPost {
			h.Set("Allow", "POST")
			refuse(w, http.StatusMethodNotAllowed, "mail.method", "an operation is a POST")
			return
		}
		if op == nil {
			s.upload(w, r)
			return
		}
		most := int64(maxBody)
		if rest == "draft" {
			most = maxDraft
		}
		s.operate(w, r, op, most)
		return
	}
	id, what, ok := strings.Cut(strings.TrimPrefix(rest, "message/"), "/")
	n, isFile := fileNumber(what)
	if !ok || !strings.HasPrefix(rest, "message/") || !isFile && what != "html" && what != "raw" {
		notFound(w)
		return
	}
	if r.Method != http.MethodGet {
		h.Set("Allow", "GET")
		refuse(w, http.StatusMethodNotAllowed, "mail.method", "this is read with GET")
		return
	}
	// The second lock beside the cookie's SameSite: these carry no token. A
	// browser that says where a request is from says it is from this host's own
	// page, and a message's HTML is asked for by a frame alone.
	site, dest := r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Sec-Fetch-Dest")
	if site != "" && site != "same-origin" || what == "html" && dest != "" && dest != "iframe" {
		s.refused(w, Forbidden)
		return
	}
	box, who, ok := s.enter(w, r, false)
	if !ok {
		return
	}
	if what == "html" {
		s.html(w, r, box, who, id)
		return
	}
	s.transfer(w, r, box, who, id, n, isFile)
}

// fileNumber reads "file/<n>", in its one spelling.
func fileNumber(s string) (int, bool) {
	d, ok := strings.CutPrefix(s, "file/")
	n, err := strconv.Atoi(d)
	return n, ok && err == nil && n >= 0 && strconv.Itoa(n) == d
}

// enter asks the core whose mailbox a request is for, and counts it. It has
// answered when ok is false.
func (s *Server) enter(w http.ResponseWriter, r *http.Request, call bool) (_ provider.Mailbox, who session, ok bool) {
	q := Ask{CSRF: r.Header.Get("X-AP-CSRF"), Origin: r.Header.Get("Origin"), FetchSite: r.Header.Get("Sec-Fetch-Site"), Authority: r.Host, Client: r.Header.Get("X-Forwarded-For"), Call: call}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		s.refused(w, Unauthorised)
		return nil, who, false
	}
	q.Session = c.Value
	a := s.core.MailBox(r.Context(), q)
	if a.Status != coremail.WayOK {
		s.refused(w, a.Status)
		return nil, who, false
	}
	who = sha256.Sum256([]byte(c.Value))
	if !s.counted(who) { // after the core's yes, so that what is counted is sessions there are
		w.Header().Set("Retry-After", "60")
		refuse(w, http.StatusTooManyRequests, "mail.rate", "too many requests; wait a minute")
		return nil, who, false
	}
	return s.open(a), who, true
}

// An operation answers a request's JSON with what is to be sent.
type operation func(ctx context.Context, box provider.Mailbox, body []byte) (any, error)

var errBadAsk = errors.New("webmail: the request does not read")

func (s *Server) operation(name string) operation {
	switch name {
	case "box":
		return folders
	case "list":
		return list
	case "message":
		return message
	}
	return s.writing(name)
}

func (s *Server) operate(w http.ResponseWriter, r *http.Request, op operation, most int64) {
	// Who asks is known before a byte of what is asked is held. A refusal is
	// sent at once: without this the server would first wait for the body.
	w.Header().Set("Connection", "close")
	box, who, ok := s.enter(w, r, true)
	if !ok {
		return
	}
	w.Header().Del("Connection")
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, most))
	if err != nil {
		refuse(w, http.StatusRequestEntityTooLarge, "mail.too_large", "the request is too large")
		return
	}
	got, err := s.called(r, who, func(ctx context.Context) ([]byte, error) {
		v, err := op(ctx, box, body)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	})
	if err != nil {
		s.failed(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	s.answer(w, who, got)
}

// called runs one call that may hold an answer of the mail server's, within a
// place and a time of its own. The place is given back when what it made is
// ready, and not when the browser has taken it. From then its bytes are counted
// among those that wait, until answer has sent them; one there is no room for
// is dropped, and the browser asks again.
func (s *Server) called(r *http.Request, who session, do func(ctx context.Context) ([]byte, error)) ([]byte, error) {
	if !s.slot(r) {
		return nil, errBusy
	}
	defer func() { <-s.calls }()
	ctx, cancel := context.WithTimeout(r.Context(), callsTime)
	defer cancel()
	b, err := do(ctx)
	if err != nil {
		return nil, err
	}
	b = bytes.Clone(b) // of its own length: what made it may have been given more
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[who]+len(b) > s.limits.Waiting || s.heldBy+len(b) > s.limits.WaitingAll {
		return nil, errBusy
	}
	s.held[who] += len(b)
	s.heldBy += len(b)
	return b, nil
}

// callsTime is how long the calls of one operation may take, all together.
const callsTime = 45 * time.Second

var errBusy = errors.New("webmail: no place for the call")

// answer sends what called made. A browser that takes none of it for the
// stall's time is given up.
func (s *Server) answer(w http.ResponseWriter, who session, b []byte) {
	n := len(b)
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.heldBy -= n
		if s.held[who] -= n; s.held[who] == 0 {
			delete(s.held, who)
		}
	}()
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	for len(b) > 0 {
		_ = rc.SetWriteDeadline(time.Now().Add(s.limits.Stall))
		n, err := w.Write(b[:min(piece, len(b))])
		if err != nil {
			return
		}
		b = b[n:]
	}
	_ = rc.SetWriteDeadline(time.Now().Add(s.limits.Stall))
}

// slot waits for a place among the calls that may hold a mail server's answer.
func (s *Server) slot(r *http.Request) bool {
	t := time.NewTimer(5 * time.Second)
	defer t.Stop()
	select {
	case s.calls <- struct{}{}:
		return true
	case <-t.C:
	case <-r.Context().Done():
	}
	return false
}

// read is an operation's JSON, with nothing in it that is not known.
func read(body []byte, into any) error {
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if d.Decode(into) != nil || d.More() {
		return errBadAsk
	}
	return nil
}

type folderView struct {
	ID     string `json:"id"`
	Parent string `json:"parent,omitempty"`
	Name   string `json:"name"`
	Role   string `json:"role,omitempty"`
	Total  int    `json:"total"`
	Unread int    `json:"unread"`
}

func folders(ctx context.Context, box provider.Mailbox, body []byte) (any, error) {
	if err := read(body, &struct{}{}); err != nil {
		return nil, err
	}
	fs, err := box.Folders(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]folderView, 0, len(fs))
	for _, f := range fs {
		out = append(out, folderView(f))
	}
	return map[string]any{"address": box.Address(), "folders": out}, nil
}

type personView struct {
	Name    string `json:"name,omitempty"`
	Address string `json:"address"`
}

func persons(ps []provider.Person) []personView {
	out := make([]personView, 0, len(ps))
	for _, p := range ps {
		out = append(out, personView(p))
	}
	return out
}

type headView struct {
	ID          string       `json:"id"`
	From        []personView `json:"from"`
	To          []personView `json:"to"`
	Subject     string       `json:"subject"`
	Preview     string       `json:"preview"`
	Received    int64        `json:"received"` // Unix seconds
	Size        int64        `json:"size"`
	Seen        bool         `json:"seen"`
	Flagged     bool         `json:"flagged"`
	Draft       bool         `json:"draft"`
	Answered    bool         `json:"answered"`
	Attachments bool         `json:"attachments"`
	Bare        bool         `json:"bare,omitempty"` // its headers are too large to list
}

func headOf(m provider.Head) headView {
	return headView{ID: m.ID, From: persons(m.From), To: persons(m.To), Subject: m.Subject, Preview: m.Preview, Received: m.Received.Unix(), Size: m.Size,
		Seen: m.Seen, Flagged: m.Flagged, Draft: m.Draft, Answered: m.Answered, Attachments: m.Attachments, Bare: m.Bare}
}

func list(ctx context.Context, box provider.Mailbox, body []byte) (any, error) {
	var q struct {
		Folder string `json:"folder"`
		Query  string `json:"query"`
		From   int    `json:"from"`
	}
	if err := read(body, &q); err != nil {
		return nil, err
	}
	if q.From < 0 || len(q.Query) > maxQuery || !utf8.ValidString(q.Query) {
		return nil, errBadAsk
	}
	p, err := box.List(ctx, q.Folder, strings.TrimSpace(q.Query), q.From)
	if err != nil {
		return nil, err
	}
	out := make([]headView, 0, len(p.Messages))
	for _, m := range p.Messages {
		out = append(out, headOf(m))
	}
	return map[string]any{"messages": out, "total": p.Total, "page": provider.PageSize}, nil
}

type fileView struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

type messageView struct {
	headView
	Cc        []personView `json:"cc"`
	Bcc       []personView `json:"bcc"`
	ReplyTo   []personView `json:"reply_to"`
	Folders   []string     `json:"folders"`
	Text      string       `json:"text"`
	Cut       bool         `json:"cut"`
	HTML      bool         `json:"html"`
	Files     []fileView   `json:"files"`
	MoreFiles bool         `json:"more_files"`
}

func message(ctx context.Context, box provider.Mailbox, body []byte) (any, error) {
	var q struct {
		ID string `json:"id"`
	}
	if err := read(body, &q); err != nil {
		return nil, err
	}
	m, err := box.Message(ctx, q.ID)
	if err != nil {
		return nil, err
	}
	files := make([]fileView, 0, len(m.Files))
	for _, f := range m.Files {
		files = append(files, fileView(f))
	}
	return messageView{headView: headOf(m.Head), Cc: persons(m.Cc), Bcc: persons(m.Bcc), ReplyTo: persons(m.ReplyTo), Folders: m.Folders,
		Text: m.Text, Cut: m.Cut, HTML: m.HasHTML, Files: files, MoreFiles: m.MoreFiles}, nil
}

// html is a message's HTML, cleaned, for the page's frame.
func (s *Server) html(w http.ResponseWriter, r *http.Request, box provider.Mailbox, who session, id string) {
	page, err := s.called(r, who, func(ctx context.Context) ([]byte, error) {
		src, err := box.HTML(ctx, id)
		if err != nil {
			return nil, err
		}
		page, _, err := coresite.CleanMail([]byte(src))
		if err != nil {
			err = provider.ErrTooLarge
		}
		return page, err
	})
	if err != nil {
		s.failed(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", framePolicy)
	h.Set("Content-Type", "text/html; charset=utf-8")
	s.answer(w, who, page)
}

// transfer sends a file of a message, or the message as received, to be saved
// and never shown: its bytes are a stranger's, at the address members sign in
// at.
func (s *Server) transfer(w http.ResponseWriter, r *http.Request, box provider.Mailbox, who session, id string, n int, isFile bool) {
	if !s.take(who) {
		s.refused(w, Busy)
		return
	}
	defer s.give(who)
	ctx, end := context.WithCancel(r.Context())
	defer end()
	slow := time.AfterFunc(s.limits.Stall, end) // no byte came from the mail server
	defer slow.Stop()

	name, size := "message.eml", int64(0)
	var body io.ReadCloser
	var err error
	if isFile {
		var f provider.Attachment
		f, body, err = box.File(ctx, id, n)
		if name, size = f.Name, f.Size; name == "" {
			name = "attachment"
		}
	} else {
		size, body, err = box.Raw(ctx, id)
	}
	if err != nil {
		s.failed(w, r, err)
		return
	}
	defer body.Close()
	if size > maxFile {
		refuse(w, http.StatusRequestEntityTooLarge, "mail.too_large", "the file is too large")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", disposition(name))
	rc := http.NewResponseController(w)
	buf := make([]byte, piece)
	for sent := int64(0); ; {
		slow.Reset(s.limits.Stall)
		got, err := body.Read(buf)
		slow.Stop()
		if sent += int64(got); sent > maxFile {
			err = errors.New("webmail: a file longer than its bound")
		}
		if got > 0 && (err == nil || errors.Is(err, io.EOF)) {
			_ = rc.SetWriteDeadline(time.Now().Add(s.limits.Stall))
			if _, werr := w.Write(buf[:got]); werr != nil {
				return
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			// The last of the answer goes out after this returns, with a time
			// of its own: the last write's may be nearly over.
			_ = rc.SetWriteDeadline(time.Now().Add(s.limits.Stall))
			return
		case err != nil:
			// Cut short, so that the browser sees a transfer that broke and
			// never a file that ends early and looks whole.
			_ = rc.SetWriteDeadline(time.Now().Add(s.limits.Stall))
			_ = rc.Flush()
			panic(http.ErrAbortHandler)
		}
	}
}

// failed answers for what the mail server said.
func (s *Server) failed(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case r.Context().Err() != nil:
	case errors.Is(err, errBusy):
		s.refused(w, Busy)
	case errors.Is(err, errBadAsk):
		refuse(w, http.StatusBadRequest, "mail.bad_request", "the request does not read")
	case errors.Is(err, errBadAddress):
		refuse(w, http.StatusUnprocessableEntity, "mail.bad_address", "an address does not read as one")
	case errors.Is(err, provider.ErrTooMany):
		refuse(w, http.StatusUnprocessableEntity, "mail.too_many", "a message may have 50 recipients at most")
	case errors.Is(err, provider.ErrNoRecipient):
		refuse(w, http.StatusUnprocessableEntity, "mail.no_recipient", "the message has nobody to go to")
	case errors.Is(err, provider.ErrNotADraft):
		refuse(w, http.StatusConflict, "mail.not_a_draft", "the message was sent already, or is no draft")
	case errors.Is(err, provider.ErrNotOwnDraft):
		refuse(w, http.StatusConflict, "mail.not_own_draft", "another program wrote this draft; save it here first")
	case errors.Is(err, provider.ErrFull):
		refuse(w, http.StatusInsufficientStorage, "mail.full", "the mailbox is full: delete something first")
	case errors.Is(err, provider.ErrMayNotSend):
		refuse(w, http.StatusForbidden, "mail.may_not_send", "the mail server lets this mailbox send nothing now; the draft is still there")
	case errors.Is(err, provider.ErrGone):
		refuse(w, http.StatusGone, "mail.file_gone", "a file is not kept any more; attach it again")
	case errors.Is(err, provider.ErrTooBig):
		refuse(w, http.StatusRequestEntityTooLarge, "mail.too_large", "the message is too large to send")
	case errors.Is(err, errSending):
		s.refused(w, Busy)
	case errors.Is(err, errSentMuch):
		w.Header().Set("Retry-After", "600")
		refuse(w, http.StatusTooManyRequests, "mail.sent_much", "this mailbox has sent as much as it may in an hour; try again later")
	case errors.Is(err, provider.ErrNoMessage):
		refuse(w, http.StatusNotFound, "mail.no_message", "no such message")
	case errors.Is(err, provider.ErrTooLarge):
		refuse(w, http.StatusUnprocessableEntity, "mail.unreadable", "the message can't be shown; download it")
	default: // and ErrUnauthorized: its app password was replaced meanwhile
		s.log.Warn("webmail: the mail server did not answer a request", "err", err)
		s.refused(w, coremail.WayUnavailable)
	}
}

// refused answers for what the core said.
func (s *Server) refused(w http.ResponseWriter, status string) {
	switch status {
	case Unauthorised:
		refuse(w, http.StatusUnauthorized, "app.unauthorized", "sign in first")
	case Forbidden:
		refuse(w, http.StatusForbidden, "app.forbidden", "this must come from this host's own page")
	case CrossOrigin: // by the name a session's other calls have: the page asks for the sign-in again
		refuse(w, http.StatusForbidden, "app.cross_origin", "this must come from this host's own page, with its token")
	case MustChange:
		refuse(w, http.StatusForbidden, "app.must_change", "change your passphrase first")
	case coremail.WayNoMailbox:
		refuse(w, http.StatusNotFound, "mail.no_mailbox", "no mailbox is joined to this user")
	case coremail.WayBroken:
		refuse(w, http.StatusNotFound, "mail.broken", "the mailbox joined to this user needs an administrator")
	case coremail.WayDisabled:
		refuse(w, http.StatusForbidden, "mail.disabled", "the mailbox is disabled")
	case Busy:
		refuse(w, http.StatusServiceUnavailable, "mail.busy", "too many at once; try again shortly")
	default:
		refuse(w, http.StatusServiceUnavailable, "mail.unavailable", "the mailbox can't be read now; try again")
	}
}

func notFound(w http.ResponseWriter) {
	refuse(w, http.StatusNotFound, "mail.not_found", "no such address")
}

// refuse answers an error. It repeats nothing the caller sent.
func refuse(w http.ResponseWriter, status int, name, message string) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	if status == http.StatusServiceUnavailable {
		h.Set("Retry-After", "5")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"name": name, "message": message}})
}

// disposition saves a file under the sender's name for it: the name itself in
// filename*, and for a browser that does not read that, one in which every
// byte that could end the header, name a path or is not printable ASCII is
// "_".
func disposition(name string) string {
	const hex = "0123456789ABCDEF"
	if len(name) > 255 {
		name = strings.ToValidUTF8(name[:255], "")
	}
	var plain, coded strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < ' ' || c > '~' || strings.IndexByte(`"\/:;%`, c) >= 0 {
			plain.WriteByte('_')
		} else {
			plain.WriteByte(c)
		}
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			coded.WriteByte(c)
		} else {
			coded.WriteByte('%')
			coded.WriteByte(hex[c>>4])
			coded.WriteByte(hex[c&15])
		}
	}
	return `attachment; filename="` + plain.String() + `"; filename*=UTF-8''` + coded.String()
}
