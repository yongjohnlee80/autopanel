# Port forwards

How a public port of the host that is not HTTPS or mail is sent on to a service: a game server, a
database for one client, SSH to a machine behind.

## A forward is a public port sent to a literal target

**Decided:** a forward has a name, a public TCP port or a range of up to a hundred, and a target:
a literal address and port. A range keeps its ports in order from the target's. The gate carries
the bytes; the core keeps the list and decides what may be one.

**A target is never a host name.** A name is resolved when a connection is made. Whoever controls
that name later controls where a public port of this host leads, and the review the administrator
read no longer describes it. A stack's port on loopback and a machine on the LAN are both literal.

**Only an address ordinary hosts have.** For IPv4, a unicast address outside `0.0.0.0/8` and
`240.0.0.0/4`. For IPv6, loopback, the unique local range (`fc00::/7`) and global unicast
(`2000::/3`). Out: the unspecified address, multicast, broadcast, link-local (where a cloud's
metadata service lives), and every special or translation prefix, such as `::/96` and
`64:ff9b::/96`. The refusals below ask "is this target this host?"; an address the kernel may
turn into another is one that question cannot be answered for, so it is not taken at all.

**TCP or UDP.** A UDP forward has its own forwarder in the gate and its own limits
([UDP](#udp)); it carries no PROXY header, which UDP has no standard place for.

**In the code:** `core/forward/forward.go` (`Normalize`), `store/forwards.go`,
`sql/deployments/*/000008_update_forwards.sql`.

## What a forward may never do

**Decided:** a forward is refused when it would:

| It would | Why |
| --- | --- |
| take a port SSH listens on | the way in to the host is not something a form can move |
| lead to this host's own SSH, from any public port | every login through it would reach `sshd` from 127.0.0.1: the login list, and the firewall's lockout guard that reads it, would no longer know where anyone came from. Another machine's port 22 is fine |
| take a port the gate, mail, another forward or another program holds | one holder a port |
| lead to one of mail's loopback ports or its management port | only the gate's user may open those, because the mail server believes the client address the gate writes in front of a connection. A forward runs as the gate too: pointed there, it would let a stranger write that address himself |
| lead to the gate's own ports or a forward's public port on this host | a loop |

"This host" is loopback and every address of its interfaces. If the interfaces cannot be read,
every address is taken for the host's: the stricter answer.

**A host that cannot be read changes nothing.** SSH's ports are found as the firewall's lockout
guard finds them. If a listener of SSH's cannot be explained, or the listeners cannot be read, no
forward is judged safe (`gate.forward.unknown`): the unexplained listener may be the one the
administrator is on.

**In the code:** `core/forward/forward.go` (`judge`), `app/forward.go` (`forwardHost`,
`forwardReserved`).

## Reviewed, then applied

**Decided:** `gate.forward.check` answers what a forward would be, or why it is refused, and its
public port's state in the firewall; it changes nothing. `gate.forward.add` and
`gate.forward.update` take that review's digest and are refused if the forward or the firewall's
answer changed since. A forward keeps its name: it is the owner of its firewall rule.

**In the panel** the review is the confirmation: **Add…** shows what the forward would be and
what adding it does to the firewall, and applies that review on Yes. When the firewall blocks the
port and AutoPanel can open it, Yes opens it as the forward's rule; when AutoPanel cannot change
this firewall, the manager's own commands are shown.

**In the code:** `core/forward/forward.go` (`review`, `digest`), `internal/ui/forwards.go`
(`addForward`, `confirmForward`).

## A forward owns its firewall rule

**Decided:** asked to (`open`), AutoPanel opens the forward's public port as the forward's own
rule (`forward:<name>`), as a stack's and mail's are theirs. The rule follows the forward's ports
and is closed when the forward is removed; a rule that was there already stays its maker's. A
firewall that refuses to open the port leaves no forward behind. The lockout guard runs on every
such change, as on any other.

Two host checks: `forward-port-blocked` when the firewall blocks a forward's port, and the
existing `firewall-owned-missing` when its rule was removed by hand. The plan to turn the
firewall on names a forward's port as that forward's.

**In the code:** `core/firewall/rows.go` (`ForwardOwner`), `core/forward/forward.go` (`add`,
`update`, `remove`), `app/firewall.go` (`ownerChecks`, `firewallUses`).

## The gate's one forwarder, and its limits

**Decided:** a forward is carried by the forwarder that carries mail's ports
([Mail](mail.md#the-gate-forwards-the-mail-ports)), told what to forward over the same link call.
A forward's stream differs in two ways it chooses: it may carry no PROXY header (most services do
not read one), and it may take connections only from named source prefixes. A source list the gate
cannot read lets nobody in.

| Limit | Value |
| --- | --- |
| Forwards | 16 |
| Public ports over every forward | 128 |
| Forwarded connections, every forward together | 64, shared equally, never fewer than 4 each |
| Connections at once from one client (an IPv4 address, an IPv6 /64) | 8 unless set, 64 at most |
| A silent connection is kept | 10 minutes unless set, a day at most |

**Why so few connections:** every forwarded connection is held in the gate's memory beside mail's
and the sites', under one total of 200. Forwards may take 64 of it, so mail keeps at least 136.
The total is not raised for forwards: the gate's memory is sized for it.

**Adding or removing a forward changes every forward's share, and cuts nobody off.** A stream
whose share alone changed keeps its listener and its open connections; the new share holds from
the next connection.

**In the code:** `host/gate/stream.go` (`lets`, the `Plain` stream, `sameButShare`), `core/forward/forward.go`
(`StreamsOf`, the constants at its top), `app/streams.go` (`SetForwards`).

## UDP

**Decided:** UDP has no connection, so the gate keeps a pairing for each client that sent a
datagram: a socket of its own to the target. The kernel then brings the target's answers back to
that pairing alone, and **an answer is only ever sent to the client whose datagram opened it**.
The target sees the gate's address, not the client's.

**A source address can be forged,** since nothing is shaken hands on. So a pairing is unanswered
until the target has answered and the client has sent again, which someone who forged the address
and does not see the answers cannot do. Until then a pairing:

- lives five seconds;
- is sent at most four datagrams;
- is the first to go when the table is full.

So forged sources cannot hold the table against real clients, and a forged address can be aimed
at with only a handful of the target's answers. An answered pairing ends after a minute without a
datagram either way, unless the forward says otherwise.

| Limit | Value |
| --- | --- |
| Pairings, every UDP forward together | 256 |
| Pairings of one client (an IPv4 address, an IPv6 /64) | 16 unless set |
| A datagram's payload | 1,500 bytes; a larger one is dropped, never cut |

**What differs from a TCP forward's rules:** SSH, the gate's listeners and mail's ports are TCP,
so a UDP forward on the same number takes nothing of theirs. It is held to the UDP ports other
programs and other UDP forwards hold, and to no loop. A TCP and a UDP forward may share a number.

**The gate's memory.** Measured on a test host with the table full, 256 pairings from forty
client addresses, each sending and being answered: the gate went from 4 MB to 12, with a peak of
13. With the API's calls at their worst (about 21 MB) and 200 forwarded connections' socket
buffers (about 19 MB), the most the gate can hold at once is about 49 MB, so its unit's limit is
64 MB, raised from 40. Its file limit is 8,192.

**In the code:** `host/gate/udp.go`, `core/forward/forward.go` (`judge`, `StreamsOf`),
`deploy/autopanel-gate.service`.

## SSH to a machine behind

**Decided:** it is a forward like any other: a public port of its own to that machine's port 22.
SSH carries no host name in its first bytes, so several machines cannot share one public port by
name; each gets a port. The gate carries the bytes and never judges an SSH login. A jump host is
not built.

## Tunnels

**Decided:** a machine with no open port reaches AutoPanel, not the other way round. A small
program on it, `autopanel-agent`, dials the gate on the HTTPS port and holds one connection
open; a route or a TCP forward then reaches a service on that machine as
`tunnel://<agent>/<target>`.

**The agent's file is the only list of what can be reached.** The gate asks for a target by name.
The agent dials what its own file says for that name, or refuses. Nothing AutoPanel sends can add
a target, change an address or reach a port the file does not list, and the agent tells AutoPanel
its targets' names, never where they lead. So an AutoPanel that is broken into reaches the
services already published through it, and nothing else on that network.

**Who an agent is.** A key pair made on its own machine; the private key never leaves it.

- The administrator adds an agent by name and is given a token, once: 256 random bits, good for
  ten minutes and for one use. Only its hash is stored.
- On the machine, `autopanel-agent enroll <server>` makes the key and offers the token; the key is
  kept only once the server has taken it.
- **The agent's tarball has an installer, `install-agent.sh`,** for that machine: the user, the
  binary, the unit, the folder, then the enrolment as that user. It downloads nothing and holds no
  token: the agent reads it from the terminal. It never changes a key or a file that is there,
  and it leaves an agent that is not enrolled off, since a service with no key would only fail
  and be started again. Run with no name on a machine that has the agent, it is the upgrade.
- **Whether the agent could run is the agent's to say** (`autopanel-agent check`): it reads its
  file and finds its key as it does when it starts, dials nothing, and answers by its status: it
  could run, this machine is not enrolled, or what is here cannot be used. The installer asks it,
  as the agent's user, in place of looking for a key file itself, since the file may name the key
  elsewhere. Something there that cannot be used stops the installer: nothing is enrolled over
  it, and nothing is started or restarted. The unit asks the same before each start
  (`ExecStartPre`), so a start that cannot work fails where it was asked for; and it asks under
  the unit's own limits, which the installer's question is not under (a key under `/home` is out
  of the service's reach).
  - **The file is judged before the key is looked for.** A file that cannot be used is said to
    be so on a machine with no key too. Before, it read as "not enrolled", and the installer
    enrolled over it and only then stopped. Found in a second review.
- **An upgrade leaves the agent as its administrator had it, or leaves what was there.** Found
  in a second review: the installer enabled and started every enrolled agent, so an upgrade
  opened again a tunnel its administrator had closed. And a new agent that did not start left
  the machine with no agent, on what is often the one way in to it.
  - **The state is the administrator's.** An agent that ran is restarted. One that was stopped
    stays stopped; one that was disabled stays disabled. A masked unit stops the script before
    anything is changed. Only a first install, or a machine enrolled in that run, is enabled and
    started.
  - **What was there is kept until the new agent runs:** the binary and the unit, a linked unit
    as the link it is. Anything that ends the run early, a failed command of the script's own
    too, puts them back and starts again the agent that ran. "Runs" is the same process still
    running two seconds after the start: one that ends and is started again by systemd reads
    "active" too, and is not a start.
  - **The way back ends what the upgrade started, first.** Once the script has asked systemd to
    restart the agent, what runs is the new agent or systemd's next try of it. Both are stopped
    before the files are put back, and the agent that ran is then started and seen to stay up.
    Found in review: the way back started the old agent only when the unit was not active, so a
    try of the new agent that came up in between was taken for the old one, and ran on with the
    old files beside it. An agent the script never restarted is left running as it is.
  - **The script does not need its terminal.** An administrator upgrades over a connection
    that may run through this very tunnel, and loses it when the agent restarts. A hangup or a
    reader that stops reading does not end the run; an interrupt ends it through the way back,
    which itself is not interrupted between its stop and its start. What the run did is a line
    in the journal (`journalctl -t autopanel-agent-install`). Before, a closed pipe ended the
    script at its second line, and a hangup left the new binary installed, the agent not
    restarted and the kept files beside it.
  - **When the agent that ran cannot be started again, the script says that it is not running,**
    and gives the command to start it, on the terminal and in the journal.
  - **A file that cannot be put back does not end the way back.** The way back runs as the
    script ends, where a command that fails ends the run. A kept file that could not be moved
    into place (a file system gone read-only, a file made immovable) ended it there: after the
    stop, before the start, and before a word was said. The machine was left with no agent
    running, the new binary in place and the unit not put back. Now each file is tried, what
    could not be put back is named with where the file that was there is, on the terminal and in
    the journal, and the start is still tried. When an agent then runs on files that are not all
    the ones from before, the script says that too, and not that the agent that ran is back.
    Found by reading the script after its merge.
  - **The journal is given only sentences the script wrote itself.** What it says on the
    terminal may quote the unit's command line or the agent's own words, which are the
    administrator's to see. The journal's line, and the process list a logger's argument is in,
    get neither: a fixed sentence for each way the run can stop, with what to do next. Found in
    review: the first version passed the terminal's message on whole.
  - **A unit file changed on disk that systemd has not read yet stops the script before
    anything is changed.** systemd still answers the unit as it was, so every question above
    would be answered of the old one, and the file would be written over with its
    administrator's change in it lost. Found in review. The script says to run
    `systemctl daemon-reload` and come again.
  - The questions are asked as systemd has understood them since version 230
    (`systemctl show -p … --value`), so a host of an older release line is not refused for the
    asking.
  - **A unit set up to read another file or to run as another user is refused before anything
    is changed, whether it runs or not.** The script asks systemd for the unit's user and
    command as they are in effect, drop-ins and all, and stops when either is not the stock one,
    naming both and the drop-ins. Found in review: the check was made only for an agent that
    ran, so a stopped one was reported upgraded, its own unit gone, and could not start at the
    next boot. A drop-in that changes neither (a memory limit) is left alone, and the agent is
    upgraded. The folder's owner and mode are left alone on an upgrade for the same reason.
  - **Known and left:** a unit that is enabled on a machine with no key is started again every
    five seconds, as before this script. The script never leaves one so; a set-up by hand can.
- Whoever uses a token first becomes that agent. So the agent prints its key's fingerprint, the
  panel lists the fingerprint and the address the agent enrolled from, and the administrator
  compares them before routing anything to it.
- Removing an agent closes its tunnel at once. A tunnel is also closed when the key it came in
  with is no longer its agent's.

**On the HTTPS port, and no browser is asked for a certificate.** An agent's TLS handshake offers
one protocol name and nothing else. Only such a handshake gets the tunnel's settings: TLS 1.3 and
a client certificate, whose signature proves the agent holds its key. Every other handshake is
served as before.

- The name is read and not agreed: Go's HTTP server closes a connection whose agreed protocol it
  has no handler for. The connection is served as HTTP/1.1 for two requests only, one to enrol
  and one that becomes the tunnel.
- A request that carries a client certificate is the tunnel's. It reaches no site and no API.
- An enrolment is limited at the gate: 5 a minute from one client, 60 from everyone. A refused one
  writes nothing, so a stranger can fill no log.

**Inside the tunnel: HTTP/2 with the roles turned round.** The agent, which dialled, serves; the
gate opens a stream for each connection it needs. Flow control and keep-alive pings are HTTP/2's
own, and both ends are the standard library's.

| Limit | Value |
| --- | --- |
| Agents | 16 |
| Streams through one agent | 64, or fewer if the agent's file says |
| Streams through all of them | 128 |
| A stream's window | 64 KiB: what a reader that stops costs the other end |

- A target that speaks first (SSH) is heard at once: the stream is open before the client sends.
- A target that closes its sending side ends the stream. A protocol in which the target
  half-closes and then expects more is not carried.

**The round trip the panel shows is the gate's own measurement.** HTTP/2's keep-alive pings
are the standard library's, which does not say how long one took. So the gate times a request
of its own as the tunnel comes up and every 15 seconds after: one that names no target, which
the agent refuses at once. An agent of any version answers it, since refusing a name it does not
have is what it does. `gate.tunnel.agent.list` answers the last one as `rtt_us`, in
microseconds, and the panel shows it beside the tunnel.

- **What is timed** is from the request being handed to the connection, its turn to write come,
  to the answer's first byte arriving, as the standard library reports the two. Time the request
  waited for its turn, behind another stream's bytes, is not in the figure; the time the
  connection took to take the request is.
- **The start is taken before the write, not after it.** The first design took the standard
  library's "request written", which the goroutine that wrote notes once it runs again. On the
  same host or a near one the answer can be in by then: the start was later than the answer,
  the ping had no time to give, and the panel showed no round trip for 15 seconds. A test
  failed that way about once in 150 runs on a machine of two processors. A start taken there
  is also late by however long that goroutine waited, so a short round trip read shorter than
  it was. Asking again at once does not mend it: the next request meets the same scheduler
  (tried: three in a row were answered that way). The last header field written is noted with
  the connection's writer held and the write is what follows it, so it is never later than the
  answer.
- **A ping holds one of the 64 places while it is out,** so the tunnel never carries one
  request more than it has places, and a ping waits for none. With no place free, or another
  ping out, it is skipped.
- **It never costs a stream its place.** A stream that finds a ping in the last place takes the
  place, and the ping is given up with nothing measured. A ping is a measurement, and a stream
  is what the tunnel is for.
- A ping that fails or is given up changes nothing. The last time measured stands, so the
  figure is the last round trip that was timed, not a sign that the tunnel is well now. Giving a
  dead connection up stays the keep-alive's to do.
- The core keeps the gate's figure only when a ping could have measured it: more than zero, and
  no longer than the 15 seconds a ping is given.
- It is the time to the agent and back, through the tunnel. It says nothing of the target
  behind the agent.

**An end that is told to stop lets its streams in flight finish, for five seconds.** It is the
time the gate's own servers give the requests they are serving.

- **The agent** takes no new stream once it is told to stop, and ends when the last one in
  flight has, or after five seconds, closing what is left. A stream that never ends by itself (an
  SSH session through a forward) is cut then.
- **The gate** keeps its tunnels while its servers finish the requests they were serving, and
  closes them when those servers are done: five seconds at most, and at once when nothing was
  in flight. So a request that a site behind an agent is still answering when the gate restarts
  arrives whole, as one to a local upstream does. That holds for a request whose stream is still
  being opened, the agent dialling its target: the gate does not go by how many streams are
  open, which would not show that one.
- A forward's connections are closed when the gate stops, through a tunnel or not: that is the
  forwards' own rule, and it is not changed here. So a raw TCP connection through a forward is
  let finish when the agent restarts, and cut when the gate does.
- While the agent drains, the gate still lists its tunnel, and its connection takes no new
  stream: a new request through it is answered `502`, and a forward's new connection is closed.
  It is the answer of an agent that is away, a few seconds early.

**A route through a tunnel** sends each request as a stream, and the target sees an ordinary HTTP
request with the forwarded headers the gate sets. No connection is kept idle on one of the
agent's streams. With the agent away the answer is `502`, on a page that names neither the agent
nor the target.

**A forward through a tunnel** is one TCP port. Its public port keeps every rule of a forward;
its target is not checked as an address is, since where a name leads is the agent's file's to
say. With the agent away the connection is closed.

**Whether its target is told the client is the agent's file's to say too.** The gate names the
client to the agent with each stream it opens for a forward's connection: the client's address
and the address it reached. A target whose entry says `proxy: true` then gets a PROXY protocol v2
header naming that client before the client's bytes. The forward itself still takes no PROXY
header setting: asked for there, it is refused, with where to ask instead.

- **Why the file:** a header on a target that does not read one breaks every connection to it,
  and only the machine that runs the service knows which it is. And it is one more thing the
  server cannot turn on for a network it does not own.
- **What it gives up, said plainly:** such a target takes the server's word for who the client
  is. A server that has been broken into reaches no more targets than the file lists, as before,
  and can lie to those that take the header about where a connection came from. A target that
  lets clients in by their address should not take it.
- **A service that reads the header believes whoever sends one.** So its port that takes the
  header must be reachable by the agent alone: bound to loopback when the agent runs on the same
  machine, or let through that machine's firewall from the agent's address only. Reachable by
  others, it is told any address they like. This is the PROXY protocol's own rule for whoever
  receives it, and nothing AutoPanel can hold a target to.
- **A stream that names no client is not carried to such a target:** a route's request names
  none, and neither does a server older than the agent. The target would take that stream's
  first bytes for its header, so the agent refuses, and a route to it answers `502`.
- An agent older than this ignores what the gate names, and its file has no `proxy`.

**A host check, `tunnel-down`,** names an agent that a site or a forward depends on and that
holds no tunnel.

**Not built:** UDP through a tunnel, an agent for Windows or macOS, and tunnels to whole
networks (this reaches named services).

**In the code:** `internal/tunnel` (the streams, and `Peer`: the client a stream is for),
`internal/agent` and `cmd/autopanel-agent` (the far end), `internal/proxyv2` (the header),
`core/tunnel` (the agents and their enrolment), `host/gate/tunnel.go` (the gate's side),
`deploy/autopanel-agent.service`.
