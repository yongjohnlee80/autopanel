# Limits

What each of AutoPanel's processes may hold in memory, and what the gate may spend on HTTP and
HTTPS. The gate is the one process every site, mail port, forward and tunnel passes through, so
nothing it holds may grow with the load.

## Every process has a budget

**Decided:** one table (`internal/budget`) says for each process, the short-lived ones too, where
the kernel ends it, what Go's runtime keeps to, and what it may hold beside that. A test holds every
unit in `deploy/` to its row, and the units the code starts take their limits from it. So a limit
and its reason change together or not at all.

| Process | Ended at | Go's part | Where the figure is from |
| --- | --- | --- | --- |
| the core | 128 MiB | 50 MiB | measured with the commands it runs |
| the gate | 464 MiB, slowed at 420 | 180 MiB | arithmetic, below |
| the sites' serving process | 24 MiB, slowed at 20 | 12 MiB | not measured under a load yet |
| the drive's process | 192 MiB | 160 MiB | measured with every place taken |
| the mail page's process | 64 MiB | 40 MiB | measured with the largest messages opened twelve at a time, drafts saved, and every transfer's place taken by a slow one: 45 MiB |
| the tunnel agent, on its own machine | 64 MiB | 48 MiB | not measured under a load yet |
| a try of a bucket | 128 MiB | 96 MiB | not measured yet |
| a site's build | 768 MiB, its container 512 MB | | the container's limit |
| an image pulled for a stack | 256 MiB | | an image of 1.2 GB pulls in 96 MiB, and not in 64 |
| a stack user's namespace made | 64 MiB | | measured: 10 MiB |
| a firewall change | 128 MiB | | measured with dry runs: 10 MiB |
| a stack put back, for each 500,000 files begun | 512 MiB, slowed at 256 | 150 MiB | measured with 500,000 files: 271 MiB |
| a backup: a copy, a check or a prune | 256 MiB | 150 MiB | measured: a stack of 500,000 files, and 200 copies of 114,000, stay within it |

- **None may swap.** A process that needs more than its ceiling is ended, and says so, rather than
  slowing the host for everyone.
- **A pull is bounded for the host's sake.** Most of what it can hold is the page cache of what it
  unpacks, which the kernel takes back under a ceiling: without one, that image held 1.1 GiB.
  One that is ended for memory says so, and the limit it met.
- **A command the core runs that meets the core's ceiling is ended alone** (`OOMPolicy=continue`).
  systemd's default would stop the core for it, with every session in it.
- **A stack's service has its own definition's limit,** or none. That is the administrator's to set.
- **Go's part leaves room for the rest:** the heap's limit and what is held beside it fit where the
  kernel begins to act, and what was measured fits with an eighth to spare.

**In the code:** `internal/budget`, `deploy/*.service`; `TestEveryUnitIsItsRows`,
`TestEveryBudgetAddsUp`.

## Every part is bounded, and the unit's limit is their sum

**Decided:** each thing the gate holds has a fixed number and a fixed worst cost, the sum is kept in
the code (`WorstBytes`), and the unit's `MemoryMax` is that sum with room. A test reads the unit
file and the constants together, so a limit cannot be raised without the memory to hold it.

| Part | Limit |
| --- | --- |
| Requests being proxied | 96 at once, 24 of one client |
| Connections on the HTTPS listener | 192, 32 of one peer that is no trusted proxy |
| Connections on the HTTP listener | 32 |
| Connections waiting to be accepted | 64 on a public port, 256 on a forwarded one |
| A larger send buffer for a large download | 6 connections, 3 of one client |
| Tunnel streams | 128 ([Port forwards](forwards.md#tunnels)) |
| Forwarded TCP connections, mail's included | 200 ([Port forwards](forwards.md)) |
| UDP pairings | 256 |
| API calls | 8 ([The HTTPS API](api.md)) |

- **Each thing is counted by what holds it:** a socket's buffers by sockets, whether in use or not;
  a proxied request by requests; and an allowance for sockets closed and not yet freed. The heap
  figures are measured on a test host and rounded up.
- **A transfer of the drive's is a proxied request like any other:** it takes one of the 96 places,
  and the gate holds its buffers and never the file. The drive adds four idle connections to the sum, and the mail page four more.
- **A connection waiting to be accepted is not the gate's:** until it is accepted, the kernel holds
  it in the host's memory, outside the gate's limit. The queue's length bounds how many there are.
- `MemoryHigh` is below `MemoryMax`: the kernel reclaims and slows the gate before it would end it.
  `GOMEMLIMIT` is the runtime's own part of the sum.
- An idle gate uses a few megabytes. These are ceilings, not reservations.

**In the code:** `host/gate/bounds.go`, `deploy/autopanel-gate.service`,
`TestTheUnitsLimitsHoldTheLedger`.

## A socket's kernel buffers are fixed

**Decided:** every socket of the two listeners and every socket to an upstream has its buffers
set: for a client, 160 KiB to receive and 64 KiB to send; for an upstream, 32 KiB each way (the
kernel counts twice what is set). A client's are the listening socket's, so a connection has them
from its first byte, before the gate has accepted it.

**Why:** a socket's memory is the gate's, and a fixed buffer is a bound that is arithmetic.

**The cost is speed over a far link.** A transfer moves about half a buffer a round trip: about
1 MiB/s at 100 ms, either way. Next to the host, or behind a proxy near it (Cloudflare), the round
trip is a few milliseconds and nothing is lost.

**So a large download may take a wider send buffer.** A connection whose answer has sent 512 KiB
takes one of 6 grants if one is free: up to 1 MiB to send, until it closes. The host's
`net.core.wmem_max` caps what the kernel gives (208 KiB by default: about 3.5 MiB/s at 100 ms);
raising it on the host raises what a grant is worth. It is best effort: a client can hold a grant
idle, and then the others' downloads are slower, not refused.

- A grant is its connection's until the connection closes. It is the next connection's at once
  when the socket had nothing left to send; otherwise two minutes later, since what a closed
  socket had queued is the kernel's a while longer.
- A connection's receive buffer never changes: the window a connection may offer is settled when
  it is made. An upload is not widened.
- A forwarded port's listening socket has a small receive buffer, which a connection keeps until
  it is accepted; then it has the forwarder's own.

## Requests in flight, and connections

**Decided:** at most 96 requests are being proxied at once. One more is answered `503` with
`Retry-After: 1`, at once. It is not queued: a queue of waiting requests is memory held too.

- A request is counted, not a connection: each HTTP/2 stream takes a place, and a WebSocket holds
  its place while it is open.
- **One client has 24 places.** A client is the peer, or what `CF-Connecting-IP` names when the
  peer is a trusted proxy and the header is one plain address: an IPv4 address, or an IPv6 /64.
- **The share is for fairness, never for knowing who someone is.** A client with many addresses is
  many clients. The total holds whoever they are.
- **A listener holds a fixed number of connections,** and one peer that is not a trusted proxy (an
  address, or an IPv6 /64) 32 of them, so one address cannot fill the listener. A trusted proxy carries many clients and
  has no share of its own.
- The API and the tunnel agents arrive on the same listener. Many machines together can still fill
  it: that is a flood, which a host answers at its network's edge, not in the gate.
- HTTP/2: 16 streams a connection, frames of at most 16 KiB, and 128 KiB of unread upload held for
  one stream, 256 KiB for one connection.
- A request's headers: 32 KiB. An upstream's answer's headers: 64 KiB, and a larger answer is `502`.
- The gate speaks HTTP/1.1 to an upstream, so one request is one connection's cost.

**A host check, `gate-busy`,** says when the gate turned requests or connections away in the last
ten minutes, and how many.

## A request that stops moving is ended

**Decided:** a proxied request with no byte in either direction for five minutes is ended, and its
place freed: the wait for an upstream's answer included. Once a connection is upgraded (a
WebSocket) the limit is ten minutes, as for a forwarded TCP connection.

- One clock for both directions: an upload that is moving keeps a slow answer's wait alive.
- It bounds nothing. A client that sends a byte a minute keeps its place, at the fixed cost of a
  place. The limit only gives places back sooner.
- An answer's last bytes are sent under the same clock, and a refusal has ten seconds to be taken:
  a client that takes nothing does not keep either waiting.
- A WebSocket silent for ten minutes is closed. Clients and servers that keep one open send a ping
  far more often than that.

**In the code:** `host/gate/bounds.go` (`proxied`, `progress`), `host/gate/bounds_test.go`.

## A proxied request is read and answered at the same time

**Decided:** over HTTP/1.1 a route's proxy serves its requests in full duplex: the gate goes on
reading the request's body while it writes the answer (`ResponseController.EnableFullDuplex`).
HTTP/2 needs nothing: both at once is how it works. It is the proxy's alone: an answer of the
gate's own, such as the 404 for a host no route names, is served as the server serves any. Every
proxy of the gate's is made in one place (`forward`): a route's, a site's and the drive's.

**Why:** left to itself, Go's server closes a request's body as the answer begins, after reading
what is left of it, up to 256 KiB, itself. The gate copies that body to the upstream in a
goroutine of the transport's. An upstream answers as soon as it has the body's last byte, and that
could be before the copy had made its last read, the one that only learns the body has ended.
That read then failed on a closed body, the transport closed the upstream's connection for it,
and the answer was cut off where it was: the client was sent an answer that ends early.

- It was rare, and any request with a body could meet it. A test of the gate failed for it about
  once in 300 runs under the race detector, with the proxy's own line "read error during body
  copy … use of closed network connection" each time.
- With a body still arriving, the bytes the server read for itself never reached the upstream.
- **What is given up:** a client that sends its whole request before it reads anything, met by
  an upstream that answers at length without reading that request, can stop: each waits for the
  other. Go's server reads the rest of the body first to spare such clients. A proxy cannot: the
  body is the upstream's to read. The request then stops moving, and is ended as one that does
  ([above](#a-request-that-stops-moving-is-ended)).

**No body is read without a limit.** Once an answer is made, the server looks for the end of a
body the handler left unread, up to 256 KiB of it, to keep the connection. A client that names a
body and never sends it must not hold a connection by that, with its request's place given back.

- **An answer of the gate's own** has that reading done as the answer is written, inside the
  request and under its clock. That is why full duplex is not for those: told to read and answer
  at once, the server would do the reading only after the handler had returned, with the clock
  stopped. Found in review.
- **A proxy** closes the body before it returns (`httputil.ReverseProxy` does), so the reading is
  inside the request there too.
- **What the server reads after the handler has returned** has a deadline, the ten seconds the
  answer's last bytes have. Nothing of the gate's leaves a body to be read then; the deadline is
  for the handler that one day would.

**Known and left: an upstream's early answer leaves with the client's next bytes.** An upstream
that answers before it has read the request's body (the drive refusing an upload it has no room
for) has its answer held in the gate until the copy of the body upstream next moves: the proxy
returns, and the answer is sent, only once that copy has let go of the body.

- A client that goes on sending has the answer with its next bytes, whole, and the connection is
  ended half a second later: measured at 10 KiB a second, 0.8 MiB a second and 12 MiB a second,
  the answer came 101 ms, 21 ms and 5 ms after the request, which is each sender's next write.
- **A client that has stopped sending gets no answer.** It is ended at the request's limit, as
  any request that stops moving is, with a reset and not the upstream's words.
- The same on the code before this decision's second half, and with full duplex off: it is how
  the proxy and the server meet, not this change.
- Telling the proxy to flush each write at once (`FlushInterval: -1`) sends the answer at once
  to both, seen in the same measurement. It is not done here: it changes how every route's
  answer is written, and is a decision of its own.

**In the code:** `host/gate/bounds.go` (`duplex`, `proxied`), `host/gate/gate.go` (`forward`);
`TestAnUploadTheDriveRefusesIsNotWaitedFor`,
`TestAnAnswerBegunBeforeItsRequestWasReadToItsEndArrivesWhole`,
`TestAClientAndAnUpstreamThatWaitForEachOtherAreEnded`,
`TestARequestsBodyIsNotReadAfterItsAnswerWithNoLimit`.

## Not decided here

- Limits set from the panel, or sized from the host's memory at install.
- A limit on how often one client may ask a route (requests a minute).
