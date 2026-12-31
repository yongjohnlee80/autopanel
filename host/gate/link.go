package gate

import core "github.com/yongjohnlee80/autopanel/core/gate"

// THE LINK — what the gate process asks of the core, over the link socket.
// The gate holds no store and no key but the private keys of the sites it is
// serving: its listen addresses, its routes, each certificate and each ACME
// challenge answer come from these five verbs. The gate dials; the core never
// does. Both ends are one binary, so the shapes change together.

// The link's verbs.
const (
	VerbHello     = "link.hello"
	VerbRoutes    = "link.routes"
	VerbCert      = "link.cert"
	VerbChallenge = "link.challenge"
	VerbReport    = "link.report"
	VerbStreams   = "link.streams"
	VerbAPI       = "link.api"
	VerbSession   = "link.session"
	VerbAgents    = "link.agents"
	VerbEnrol     = "link.enrol"
)

// AgentKey is a tunnel agent the gate admits: its name, and the SHA-256 of
// its public key in hex. Neither is a secret.
type AgentKey struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// Agents is link.agents's answer: every enrolled agent, and the revision.
type Agents struct {
	Rev    int64      `json:"rev"`
	Agents []AgentKey `json:"agents"`
}

// EnrolAsk is link.enrol's param: a token someone offered, the digest of the
// key their handshake proved, and where they came from. The gate has limited
// how often; the core decides the rest.
type EnrolAsk struct {
	Token  string `json:"token"`
	Key    string `json:"key"`
	Client string `json:"client"`
}

// Enrolled is link.enrol's answer: the agent the key now is.
type Enrolled struct {
	Name string `json:"name"`
}

// TunnelState is one agent's tunnel, in the gate's report.
type TunnelState struct {
	Name    string   `json:"name"`
	Since   int64    `json:"since"` // Unix seconds
	From    string   `json:"from"`
	Streams int      `json:"streams"`
	Targets []string `json:"targets,omitempty"` // names only
	RTT     int64    `json:"rtt_us,omitempty"`  // its last ping's round trip, in microseconds; 0 before the first
}

// Stream is one port the gate forwards byte for byte to a loopback port, each
// connection preceded by a PROXY protocol v2 header naming the client.
type Stream struct {
	Name      string `json:"name"`       // "smtp": for the log and the limits
	Listen    string `json:"listen"`     // the address the gate binds: ":25"
	To        string `json:"to"`         // the loopback address it forwards to: "127.0.0.1:10025"
	IdleSecs  int    `json:"idle_secs"`  // a connection with no byte either way for this long is closed
	PerClient int    `json:"per_client"` // connections at once from one client (an IPv4 address, an IPv6 /64); 0: no limit of its own
	Share     int    `json:"share"`      // at most this many of Total; 0: Total
	// Proto is "udp" for a UDP stream (udp.go); "" or "tcp" for TCP. A UDP
	// stream has no header to send: Plain says nothing of it.
	Proto string `json:"proto,omitempty"`
	// Plain forwards the bytes with no PROXY header in front: for a target
	// that does not read one. Mail's ports are never plain.
	Plain bool `json:"plain,omitempty"`
	// Allow limits the clients to source prefixes, separated by spaces; empty
	// means any address. (One string, so a Stream stays comparable.)
	Allow string `json:"allow,omitempty"`
	// Greets marks a target that speaks first, in the clear, once it has read
	// the PROXY header: the gate probes it (stream.go, probe).
	Greets bool `json:"greets,omitempty"`
}

// Streams is link.streams's answer: every stream, the limit they share, and
// the revision. No streams is the usual answer: only mail has them.
type Streams struct {
	Rev     int64    `json:"rev"`
	Total   int      `json:"total"` // forwarded connections at once, every stream together
	Streams []Stream `json:"streams"`
}

// Hello is link.hello's answer: the gate's whole configuration.
type Hello struct {
	Version string   `json:"version"` // the core's, for the log
	HTTPS   string   `json:"https"`   // the TLS listener's address
	HTTP    string   `json:"http"`    // the plain listener's address
	Trusted []string `json:"trusted"` // the proxies whose CF-Connecting-IP is believed, as prefixes
	// SiteSocket is the serving process's socket, which the gate dials for
	// a site's route; "" when this host has none.
	SiteSocket string `json:"site_socket,omitempty"`
	// DriveSocket is the drive's process's, for the application host's
	// drivePrefix paths; "" from a core that has no drive.
	DriveSocket string `json:"drive_socket,omitempty"`
	// MailSocket is the mail page's process's, for the application host's
	// mailPrefix paths; "" from a core that has no mail page.
	MailSocket string `json:"mail_socket,omitempty"`
}

// After is link.routes's param: the revision the gate holds, 0 for none.
type After struct {
	After int64 `json:"after"`
}

// Routes is link.routes's answer: the whole table, its revision, and the
// HTTPS API's settings, which change the same way.
type Routes struct {
	Rev    int64            `json:"rev"`
	Routes []core.RouteView `json:"routes"`
	API    *API             `json:"api,omitempty"`  // nil: the API is off
	Apps   *Apps            `json:"apps,omitempty"` // nil: both application hosts are off
}

// The kinds of host the applications are served on; a session belongs to the
// one it was made on (internal/auth).
const (
	HostApp   = "app"   // mail and drive
	HostAdmin = "admin" // the admin application
	// HostDevices is where a member's devices open the drive. It has no page
	// and no session: a device signs in with every request.
	HostDevices = "dav"
)

// Apps is what the gate needs to serve the browser applications' hosts: each
// name ("" when it is off) and who may reach it. An empty Allow lets anyone
// reach the app host; an empty AdminAllow lets nobody reach the admin host.
type Apps struct {
	Host       string   `json:"host"`
	Allow      []string `json:"allow"`
	AdminHost  string   `json:"admin_host"`
	AdminAllow []string `json:"admin_allow"`
	DavHost    string   `json:"dav_host,omitempty"`
	DavAllow   []string `json:"dav_allow,omitempty"`
}

// API is what the gate needs to serve the HTTPS API: the one host it is
// served on, who may reach it, and the verbs whose body may be larger than the
// default. The gate never guesses a limit.
type API struct {
	Host  string    `json:"host"`
	Allow []string  `json:"allow"` // source prefixes; none: any address
	Large []APIVerb `json:"large"`
}

// APIVerb is a public verb that takes a larger body.
type APIVerb struct {
	Verb    string `json:"verb"`
	MaxBody int    `json:"max_body"`
}

// APIAsk is link.api's param: one call of the HTTPS API, as the gate received
// it. The gate has checked its shape and its rate; the core decides the rest.
type APIAsk struct {
	Verb      string `json:"verb"`
	Param     []byte `json:"param"`      // the request's JSON body; empty for none
	Token     string `json:"token"`      // as the client sent it: the gate never reads it
	Client    string `json:"client"`     // the address the gate saw, for the audit log
	RequestID string `json:"request_id"` // validated or made by the gate
	// On an application's host, in place of a token: the host's kind, the
	// session cookie's value, and what the request says of where it came
	// from. The gate passes them as sent and decides nothing with them.
	Host      string `json:"host,omitempty"`       // HostApp, HostAdmin; "" for the API's host
	Authority string `json:"authority,omitempty"`  // the Host header, its port with it, which Origin must name
	Session   string `json:"session,omitempty"`    // the cookie's value
	CSRF      string `json:"csrf,omitempty"`       // the X-AP-CSRF header
	Origin    string `json:"origin,omitempty"`     // the Origin header
	FetchSite string `json:"fetch_site,omitempty"` // the Sec-Fetch-Site header
	Method    string `json:"method,omitempty"`
}

// SessionAsk is link.session's param: signing in, asking about, renewing the
// second token of, or signing out of a browser session on an application's
// host. Param is the sign-in's body ({name, passphrase, code}).
type SessionAsk struct {
	Op        string `json:"op"` // SessionOpen, SessionGet, SessionCSRF, SessionEnd
	Param     []byte `json:"param,omitempty"`
	Host      string `json:"host"`
	Authority string `json:"authority"`
	Session   string `json:"session,omitempty"`
	CSRF      string `json:"csrf,omitempty"`
	Origin    string `json:"origin,omitempty"`
	FetchSite string `json:"fetch_site,omitempty"`
	Method    string `json:"method"`
	Client    string `json:"client"`
	Agent     string `json:"agent,omitempty"` // the User-Agent header, cut short
	RequestID string `json:"request_id"`
}

// The operations of link.session.
const (
	SessionOpen = "open" // POST /v1/session
	SessionGet  = "get"  // GET /v1/session
	SessionCSRF = "csrf" // POST /v1/session/csrf
	SessionEnd  = "end"  // DELETE /v1/session
)

// SessionAnswer is link.session's answer: a body or a refusal, and what to do
// with the cookie: set it to Cookie, or clear it. Neither a body nor an error
// is 204.
type SessionAnswer struct {
	Result []byte    `json:"result,omitempty"`
	Error  *APIError `json:"error,omitempty"`
	Cookie string    `json:"cookie,omitempty"`
	Clear  bool      `json:"clear,omitempty"`
}

// APIAnswer is link.api's answer: the verb's result as JSON, or why not.
type APIAnswer struct {
	Result []byte    `json:"result,omitempty"`
	Error  *APIError `json:"error,omitempty"`
}

// The kinds of APIError, which the gate turns into a status.
const (
	APIToken     = "token"     // no valid token: 401
	APIForbidden = "forbidden" // the role may not: 403
	APINotFound  = "not_found" // no such public verb: 404
	APIBadParam  = "bad_param" // the body is not what the verb takes: 400
	APIFailed    = "failed"    // the verb refused, with a declared error: 422
	APIInternal  = "internal"  // nothing a caller may read: 500
	APIBusy      = "busy"      // too many waiting, try again: 503
)

// APIError is a refusal as the API's caller sees it.
type APIError struct {
	Kind    string `json:"kind"`
	Code    int64  `json:"code"`
	Name    string `json:"name"`
	Message string `json:"message"`
}

// Name is link.cert's param. With ALPN the gate asks for the TLS-ALPN-01
// challenge certificate of an order in flight for Name.
type Name struct {
	Name string `json:"name"`
	ALPN bool   `json:"alpn,omitempty"`
}

// Cert is link.cert's answer: the chain (DER, leaf first) and the private key
// (PKCS #8, DER).
type Cert struct {
	Chain    [][]byte `json:"chain"`
	Key      []byte   `json:"key"`
	NotAfter int64    `json:"not_after"` // Unix seconds
}

// ChallengeAsk is link.challenge's param: an HTTP-01 request the gate got.
type ChallengeAsk struct {
	Host string `json:"host"`
	Path string `json:"path"`
}

// ChallengeAnswer is link.challenge's answer. Handled is false for a request
// that is no challenge of the core's: the gate serves it as any other.
type ChallengeAnswer struct {
	Handled bool   `json:"handled"`
	Status  int    `json:"status"`
	Body    []byte `json:"body"`
}

// Report is link.report's param: the gate's request counts since it started,
// its process and the memory it holds now.
type Report struct {
	HTTPSRequests int64  `json:"https_requests"`
	HTTPRequests  int64  `json:"http_requests"`
	PID           int    `json:"pid"`
	MemoryBytes   uint64 `json:"memory_bytes"` // resident memory; what the runtime holds where that cannot be read

	StreamsOpen    int64 `json:"streams_open"`    // forwarded connections now
	StreamsServed  int64 `json:"streams_served"`  // forwarded since the gate started
	StreamsRefused int64 `json:"streams_refused"` // closed by a limit since the gate started

	// ProbedAt is when the gate last probed its streams' targets (Unix
	// seconds; 0: not yet), and Unproxied the streams whose target spoke
	// without waiting for a PROXY header: it no longer reads the client's
	// address from the gate.
	ProbedAt  int64    `json:"probed_at"`
	Unproxied []string `json:"unproxied"`

	// The public listeners' bounds (bounds.go): connections held now and closed
	// by a limit since the gate started; requests being proxied now and
	// answered 503 by a limit since it started.
	ConnsOpen      int64 `json:"conns_open"`
	ConnsRefused   int64 `json:"conns_refused"`
	ProxiedNow     int64 `json:"proxied_now"`
	ProxiedRefused int64 `json:"proxied_refused"`

	// Tunnels is the agents connected now.
	Tunnels []TunnelState `json:"tunnels,omitempty"`
}
