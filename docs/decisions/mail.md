# Mail

How AutoPanel runs mail: Stalwart, as a stack of its own, behind the gate. This page grows with the
mail work; what is here is what the code already relies on.

## The gate forwards the mail ports

**Decided:** the gate, which already binds 80 and 443 without root, also binds the mail ports (25,
465, 587, 993) and forwards each connection byte for byte to the mail stack's port on loopback,
sending a PROXY protocol v2 header first so Stalwart sees the client's address. The core names the
ports over the link (`link.streams`); there are none until mail is set up.

**Why the gate:** the mail ports are below 1024, and the gate is already the one process allowed
to bind such ports, in AutoPanel's tightest sandbox. Lowering `ip_unprivileged_port_start` would let
every user bind them; a root container would undo what rootless stacks are for. The gate never reads
a byte after the header: 25 and 587 start in clear text and upgrade with STARTTLS, so the TLS is
Stalwart's.

**Limits:** at most 200 forwarded connections for every mail port together, with IMAP allowed up
to 150 of them (phones hold IDLE connections). Each port has its own limit per client (an IPv4
address, an IPv6 /64), 20 on the SMTP ports and 50 on IMAP (a household behind one address). A
connection with no byte either way is closed after its idle limit: 31 minutes on IMAP, which
clients re-issue within 29 (RFC 2177), and 10 on the others. The check runs every quarter of the
limit, so a silent connection ends between the limit and a quarter past it.

**Memory:** each direction is one splice between two TCP connections, so the gate holds no buffer
of its own per connection. The kernel charges socket buffers to the gate's memory, and autotuned
ones grow to megabytes: unbounded, 200 connections pushing at once took the gate far past its 40 MB.
Each forwarded socket's buffers are therefore capped, smaller on the client's side (the internet's,
where a small window is enough for mail) than on the service's (loopback, whose large segments need
more). Measured under the gate's own unit: 200 connections across the four ports beside plain HTTP
traffic peak at 17 MB; 150 clients uploading to a service that has stopped reading peak at 36 MB.

**A write deadline is never set while splicing:** it could expire with bytes inside the splice's
pipe, and they would be lost. Only a read deadline is used, which ends a wait for bytes and never a
transfer; a peer that stops reading is ended by the idle limit, which closes both sides.

**In the code:** `host/gate/stream.go` (the forwarder, the limits, `pipe`, `proxyHeader`),
`host/gate/link.go` (`Stream`, `Streams`), `app/streams.go` and `app/link.go` (the core's side).

## Only the gate reaches the mail ports

**Decided:** an nftables table of AutoPanel's, `inet autopanel_loopback`, drops every loopback
connection to the mail stack's forwarded ports that the gate's user did not make, and every one to
its management port that neither root nor the mail page's process (`autopanel-mail`) made. A oneshot unit loads it at boot, ordered after the
distribution's nftables and before the mail stack user's systemd, and loads it again whenever
nftables restarts. The core checks it at its start and at every reconcile, and loads it again when
it is missing or changed. A host set up by a version whose rule was another gets this one at that
check, its file too.

**Why:** rootless port forwarding delivers every connection to the stack from the same address,
whoever made it. Stalwart trusts PROXY headers from that address, so without the rule any local user
or container could name any client: pass SPF with a forged address, escape rate limits, or relay
through Stalwart by claiming a local one. The rule makes the set of processes that can send a header
the gate alone.

**Not a firewall policy:** the table lets nothing in and opens nothing; it only refuses some
loopback connections. The firewall itself stays ufw's or firewalld's.

**Wants, not Requires:** the stack user's systemd only `Wants` the rule's unit. `Requires` passes a
restart on, so every nftables restart would restart the mail stack. The cost of `Wants` is that a
rule that fails to load at boot does not hold the stack back, which is why the core's check runs
first thing at its start.

**A set of ports, not a range:** the table lists the forwarded ports one by one, so a stack that
publishes another loopback port between them is not caught by it.

**The management port's second user** signs in there as one joined mailbox, with an app password the
core handed it for a request (the mail page's process, below). It holds no key of the server's, and
opens none of the forwarded ports. A host that lacks the user has a rule that names root alone.

**A third port** is a mail server's that is being tried ([below](#the-mail-server-moves-by-a-reviewed-step)):
root's alone.

**In the code:** `host/mail/loopback.go` (`Rules`, `managers`, `Unit`, `DropIn`, `Install`, `Check`,
`Ensure`, `Remove`), `internal/hostcmd` (`Nft`).

## The mail stack is AutoPanel's

**Decided:** the stack named `mail` is written by AutoPanel (`mail.setup.apply`), from a definition
compiled into it: Stalwart pinned by digest, as user 2000 under keep-id, a read-only root, its
`etc`, `data` and `log` folders as data, every port on loopback only, a 512 MB memory limit ([why](#the-mail-servers-memory)), and one
capability. It is then reviewed and applied as any stack. No other stack may be named `mail` or
publish its loopback ports, and an import of that name is refused (`services.reserved`). A mail
definition edited by hand is reviewed with a warning, since Mail may no longer manage it. Mail is
recorded only when its stack is added, so while a setup is open (being reviewed, or waiting for
Add and start) the guard admits the stack `mail` with AutoPanel's own definition, and still
refuses any other.

**Why AutoPanel writes it:** Mail's panels depend on the stack's shape: its ports, its management
port, its folders. A definition the administrator wrote could move any of them.

**The one capability:** Stalwart's binary carries `NET_BIND_SERVICE` as a file capability, and
with every capability dropped the kernel refuses to run it. It is kept; in a rootless container it
reaches only the container's own namespaces, and Stalwart binds no port below 1024 (it listens on
2525, 4465, 5587 and 9993 inside its container).

**How the services module knows:** the mail module is its `Guard`: it names the stack it owns,
adds its findings to that stack's review, reserves its ports, and masks what its logs must not show.
`core/services` imports nothing of mail's.

**In the code:** `core/mail/stack.go` (`compose`, `Ports`), `sdk/stalwart/product.go` (`Compose`), `core/mail/module.go` (`Owns`,
`Review`, `Reserved`, `Mask`), `core/services/module.go` (`Guard`).

## Setting mail up is one transaction

**Decided:** **Mail → Set up mail** (`mail.setup`) checks the host and the first domain and
answers the mail stack's review, reviewed from the definition in memory; it writes nothing. The
answers wait in the core's memory. **Add and start** on that review (`mail.setup.apply`, given the
review's sha256) makes every write, in this order: the stack's user, the loopback rule, the
definition in the stacks' directory, the stack added and started, mail's ports opened in the
firewall (the ones the review ticked: [the firewall](firewall.md#mails-ports)), the sealed
settings, and last the `mail` row that makes mail set up. A step that fails undoes the ones before it (the rule and the
definition are taken off again). Once the stack is registered, its apply keeps its own journal and
is not undone: asking again finishes it, and the record follows. Asking again works after a core
restart too: while mail is not recorded, Set up mail reviews the registered stack's definition
(`services.Check`) instead of a draft, and the apply goes on from the steps done.

- Leaving the review, quitting the panel or restarting the core leaves no trace: Set up mail opens
  again, and the panel offers the answers it was given.
- A `mail` row with Stalwart never set up and no stack (what v0.2.6 left when its review was quit)
  is half a setup: the next Set up mail drops it.
- The stack's user, once made, stays after a failed apply: it owns nothing, and the next apply
  makes it again.

**Why:** v0.2.6 recorded mail as set up before its stack was reviewed. Quitting at the review left
mail "set up" with no stack, and the panel offered no way back.

**In the code:** `core/mail/module.go` (`setup`, `apply`, `untaken`), `core/services/apply.go`
(`CheckDraft`), `host/services/stage.go` (`StageDraft`), `internal/ui/mail.go` (`runMailSetup`).

## Setting Stalwart up

**Decided:** once the mail stack runs, the core sets Stalwart up through its API, with no secret in
a file:

1. It reads the one-time password Stalwart printed at its first start from the stack user's
   journal, and sets Stalwart up with it (the `Bootstrap` object: the host name, the first domain,
   no certificate of Stalwart's own, no DKIM key yet).
2. Stalwart answers with its permanent administrator, which the core seals at once. A restart ends
   the one-time password.
3. As the administrator, the core moves the listeners to their ports, has the four forwarded ones
   trust PROXY headers from the mail stack's network, drops the listeners mail does not use (POP3,
   ManageSieve, Stalwart's own HTTPS), and makes an API key for itself, sealed. A restart applies
   the listeners.
4. Only then is mail marked set up, and the gate starts forwarding.

Each step checks what the one before left, so a bootstrap interrupted anywhere carries on from
there.

**The trusted source is read from Podman:** with netavark, rootless forwarding delivers every
connection to Stalwart from inside the stack's own network (from its container's address). The
network holds the mail container alone, so its subnet, as Podman reports it, is what Stalwart
trusts. It is never written into the code: another network backend (pasta) forwards from elsewhere.

**So the mail stack runs Stalwart alone:** a second service in it would share that network, and
could send Stalwart a forged PROXY header container to container, past the gate and the loopback
rule. Its review refuses a second service (`mail-one-service`), and the bootstrap trusts the subnet
only when Podman lists Stalwart's container alone on it. Webmail does not join that stack either:
it is to be a page of AutoPanel's own, served by a process of AutoPanel's that reaches the mail
server as the core does (decided, not built; a member's mailbox is a join, and webmail's way in,
below, are its first parts).

**Sealed under the master key:** mail's settings, Stalwart's administrator and the core's API key,
in the store's secret table, as the Cloudflare token is. With the vault locked, set-up and the
verbs that need Stalwart wait for root's login.

**The one-time password in the logs:** it is in the stack's journal while it is valid (root, the
stack's user and the journal's groups can read that). `services.logs` shows it as `[hidden]`, and
only the core can reach the management port it works on.

**Stalwart's administrator is not a mailbox:** it is how AutoPanel manages Stalwart. Mail's account
verbs leave it out, and refuse to change or remove it (`mail.admin_account`).

**Nor is it an account to a removal.** The mail server lists its administrator as an account of
the first domain, on every host that is set up (asked of a server of the pinned version: it
answers `admin@<first domain>`, in that domain, as an administrator). Mail's list leaves it out,
and "has accounts" means mailboxes.

- **Removing mail** is refused while a mailbox exists, and not for the administrator, which goes
  with the server. Before, it counted every account the server listed, so it answered
  `mail.has_accounts` for ever: mail could not be removed while it ran. Found in a second review;
  a live removal had never been run.
- **The first domain is not removed from under the administrator.** With a mailbox it is
  `mail.domain_has_accounts`, as any domain. With none it is `mail.domain_holds_admin`, which says
  that it goes when mail is removed. Before, it read "has accounts" with none listed.
- **Not shown on a live host:** the two refusals were seen in tests with the administrator
  placed as a bootstrap leaves it, and the server's listing was read from a real one. Mail was
  not removed on a host to see it.
- **The tests' stand-in server has an administrator now,** made with its first domain as a real
  one's is. It had none unless a test added it, so every test of a removal ran on a server no
  host has, and the fault above passed them all. With it, five tests of removing mail that were
  already there fail on the code before ("mail still has accounts").

**In the code:** `core/mail/module.go` (`Run`, `bootstrap`), `core/mail/bootenv.go`,
`sdk/stalwart/product.go` (`Bootstrap`), `sdk/stalwart/jmap.go`,
`host/mail/host.go` (`Journal`, `Forwarder`), `store/mail.go`,
`sql/deployments/*/000005_update_mail.sql`.

## Mail domains are registry domains

**Decided:** a domain receives mail only if the registry holds it by its exact name. Removing a
registry domain that receives mail is refused (`gate.domain_has_mail`): the gate asks the mail
module through `DomainUsers`, and imports nothing of it. A mail domain with accounts is not removed.

**In the code:** `core/gate/domain.go` (`DomainUsers`), `core/mail/module.go` (`Uses`,
`domainRemove`).

## Removing a mail domain

**Decided:** `mail.domain.remove` takes a domain down in an order that asking again finishes:

1. The accounts and aliases are checked while the mail server holds the domain: a domain with an
   account, or an alias of another domain's account, is refused. Once the server no longer holds
   it, the check was passed.
2. The mail server removes the domain **with its DKIM keys**. A domain that is refused keeps its
   keys, so it signs as it did.
3. The DNS records AutoPanel published for it are withdrawn: those and no others.
4. Last, its row goes, and its DKIM rows in the same transaction.

**A record that cannot be withdrawn does not keep the domain.** The DNS provider may be failing,
or the zone may be beyond the token's reach. The removal goes on, and the store keeps naming each
record until it is withdrawn. Every pass withdraws the records of a domain that is no longer
mail's, and says so among its errors while it cannot. So a record is not left published for good:
left, it would be a stranger's later, when the name is someone else's.

- **A domain added again is mail's again, at once.** A pass does not go by the list of domains it
  read as it began: before it withdraws an owner's records it reads the domains anew, under the
  lock a domain is added under. A domain added again before that keeps its records. One added
  while its records are being withdrawn waits for that to end, and the pass after publishes for
  it anew. A reading that fails withdraws nothing.
- **Removing mail withdraws them too,** with each current domain's and the mail host's, and is
  refused while one cannot be withdrawn: it drops the store's rows, and a record dropped
  unwithdrawn would stay published with nothing left that names it. That holds with no DNS token
  as well ([Removing mail](#removing-mail)).
- **One record the provider will not delete does not keep the others published.** Each of a
  removed domain's records is tried, at its removal and at every pass after. The store goes on
  naming the ones that were not deleted, and the pass names them in what it reports.
- **Nothing is written for mail that is being forgotten.** A pass reads mail's state when it
  begins and may take minutes; a removal of mail withdraws every record and then drops the rows
  that name them. A pass that reached an owner's records between the two published them again,
  and the drop forgot them: records left published with nothing that names them. So a removal
  holds a lock from before it takes anything down to its drop, and three things take that
  lock's read side and look that mail is still set up before they write:
  - a pass, to publish an owner's records. It publishes for the mail it began for: mail removed
    since, set up again or not, is another, and nothing is published for the one before. A
    pass knows it by a count of mail's removals in this run of the core, not by the new mail's
    host and the second it was made in, which can be the same. The loop reads that count
    together with mail's state, under the removal's lock, and hands the pass both;
  - a takeover (`mail.records.takeover`), which adds AutoPanel to an SPF record and notes that
    it did. Beside a removal that note was written after the drop;
  - the adding of a domain, which waits for a pass that is withdrawing what the same domain's
    removal left. A whole removal of mail could run in that wait, and the domain's row was then
    written after the drop: a later setup that named the domain first failed on it.

  One that is writing is waited for, before anything is taken down, and what it wrote is
  withdrawn or dropped with the rest; one that comes after finds mail gone. A removal's wait is
  for the DNS provider's answers to a call in flight: seconds, as a rule. The lock is its own,
  apart from the one that orders a domain's coming back with the withdrawal of what its removal
  left: a pass would hold that one through its publishing, and adding a domain would wait for
  all of it.
- **A row is forgotten only while it names the record that was withdrawn.** The removal of one
  domain is not ordered with a pass's publishing, and need not be: what a pass publishes for a
  domain removed meanwhile is named in the store all the same, mail goes on, and a pass
  withdraws it, the same one when it comes to that step after, or the next. That holds because
  of how a row is forgotten. A withdrawal reads an owner's rows, asks the provider to delete
  each record, and forgets its row. A pass may publish in between: a record that was gone at
  the provider is made again, and its new id written into the same row. Forgetting that row by
  its name deleted the only thing that named the new record. So the store forgets a row only
  while it still holds the id that was withdrawn (`DeleteOwned`).
- **Mail set up again has its first pass at once.** The loop kept the time of its last pass
  through a removal of mail, so mail set up again in the same run of the core published nothing
  for up to an hour. It remembers the count of mail's removals at its last pass, and a pass
  after one more removal does not wait for it.
- **A record is withdrawn only while it still holds what AutoPanel published.** The withdrawal
  may come long after the removal: with no token it waits, for months if need be, until one is
  set. Meanwhile the domain may have gone to another mail provider by its records being edited
  in place, and the DNS provider keeps a record's id when it is edited. Deleting by the id alone
  would then delete a live record of a domain that is no longer mail's. So each record is looked
  at in the zone first: one that holds what AutoPanel wrote is deleted; one that holds something
  else is someone's now, and is left as it is, forgotten, and said once (in the pass's report,
  or in a removal's answer). The same holds for a retired DKIM record of a domain that stays.
  The code already left a wanted record that was changed in place (`different`).

**Why the keys go with the domain, and why the order.** Stalwart keeps a domain that anything
names, and a DKIM key names its domain; its refusal (`objectIsLinked`) does not say what holds
the domain. AutoPanel makes a domain's first keys within a minute of adding it, so without this a
domain could be removed only in its first minute. The keys cannot be given back: nobody holds
their private halves but the server. So the SDK removes them only once it has seen that nothing
else holds the domain. A user or a group in it holds it, and so does an alias in it, switched on
or off.

**Not handled:**

- A removed domain whose zone the token can no longer reach is reported by every pass, until a
  token reaches it. Mail is not removed until then either, unless it is told to leave records
  ([Removing mail](#removing-mail)).
- With no DNS token, nothing is withdrawn and no pass says so. The store keeps naming the records
  AutoPanel wrote, and a pass withdraws them once a token is set.
- A record made in a zone that has since left the token's reach, while the token still reaches a
  zone above it, is taken for withdrawn. The zone is looked up by name each time, and the nearest
  one the token reaches is asked: it answers that it has no such record, which is also what a
  record already gone answers. It takes one zone nested in another in the same account.
- The wait of a removal of mail, for a pass, a takeover or the adding of a domain, cannot be
  given up while it lasts. When whoever asked has gone by the time the other is through, the
  removal ends there, with nothing taken down, and asking again does it. What it waits for is a
  call to the DNS provider or the mail server in flight; the DNS provider's client gives a call
  20 seconds.
- A pass that is running while mail is removed is kept from publishing, and from nothing else.
  What it saw is kept in memory as the last pass's, though the removal cleared that, until the
  first pass of a later setup; and a DKIM row it writes for a key the mail server took a moment
  before, and after mail's rows were dropped, stays in the store. Neither leaves a record
  published. It still withdraws what a removed domain left, as the removal itself does.
- The SDK looks for accounts, groups and aliases. Were a domain held at the mail server by
  something else, its keys would be removed and the domain then refused, with the server's words:
  it would stay, and sign nothing until the next pass gives it a pair afresh (below). No such
  object is known.
- **A removal stopped after the keys went is mended at the next pass.** The keys go one call
  each and the domain after them, so a call that times out, the server restarting or the core
  killed in between leaves the domain the server's and mail's, with its rows in the store and no
  key at the server. Found in a second review: the rows then kept the rotation from making a
  pair, the pass withdrew the keys' records, and the domain sent mail unsigned for the ninety
  days a pair lasts, with nothing saying so. Asking the removal again finished it; nobody was
  told to.
  - **The rotation retires a row whose key is gone,** and the domain gets a pair afresh, under
    selectors not used before (a resolver may still hold the old key under the old one). A pair
    in flight that lost one key gets its mate. Retired as a rotation retires a key: its record
    stays published for a week, for mail it signed that is still on its way.
  - **When a key is gone:** at once, when the server lists none of the domain's keys; after a
    day, when it lists the domain's others and no pass has seen this one. One list short of a key
    forgets nothing: a server answering in part is no word that the key is gone. The day is
    counted in memory, so a core started again counts it anew.
  - The pass says so, among its errors: which key is not listed, and which is retired.
  - A signing key that is not listed does not stop the next pair from taking over.
  - **A key retired so may come back,** listed and signing. It signs on, its record published,
    until a whole pair signs in its place, and is told to stop then; its week begins there.
  - **A row is deleted only when AutoPanel removed its key.** A retired key that a week of passes
    never listed is marked gone: its record is withdrawn, and the row stays with the domain, so
    that the key is known, and stopped, should it ever be listed again. Passes more than six
    hours apart do not add up to an absence.
  - The same mends rows an older removal left behind, which a domain added again would
    otherwise never sign past.

**In the code:** `core/mail/module.go` (`domainRemove`, `domainAdd`, `remove`, `recordsTakeover`,
`Run`), `core/mail/sync.go` (`withdrawRemoved`, `withdrawIfRemoved`, `keepIfOurs`),
`store/mail.go` (`RemoveDomain`, `Owners`, `DeleteOwned`),
`sdk/stalwart/server.go` (`RemoveDomain`), `sdk/stalwart/jmap.go` (`InDomain`); the conformance
suite's `RemovingADomainTakesItsDKIMKeys`, `TestARemovedDomainsRecordsAreWithdrawnByALaterPass`,
`TestAPassThatCannotReadTheDomainsWithdrawsNothing`,
`TestADomainAddedAgainDuringAPassKeepsItsRecords`,
`TestADomainIsNotAddedAgainWhileItsRecordsAreWithdrawn`,
`TestRemovingMailWithdrawsWhatARemovedDomainLeft`,
`TestRemovingMailIsRefusedWhileItHasNoTokenToWithdrawWith`, `TestAMailDomainGoesWithItsDKIMRows`,
`TestAPassDoesNotPublishForMailThatIsRemoved`,
`TestAPassThatPublishesForADomainRemovedMeanwhileIsUndone`,
`TestATakeoverWritesNothingForMailThatIsRemoved`,
`TestARowIsForgottenOnlyWhileItNamesTheRecordWithdrawn`,
`TestADomainIsNotAddedToMailThatIsRemoved`, `TestAPassRunsAtOnceWhenMailIsSetUpAgain`,
`TestARemovalGivenUpWhileItWaitsTakesNothingDown`, `TestAPassIsForTheMailItBeganFor`,
`TestTheLoopsPassIsForTheMailItRead`.

## The mail host's certificate is AutoPanel's

**Decided:** the mail host's certificate comes from AutoPanel's own certificate manager, which
admits the mail host's name though no route holds it, and is handed to Stalwart through its API:
the first one is made and Stalwart restarted once (a new certificate is served only after a
restart); a renewal is an update, served at once after `ReloadTlsCertificates`. Stalwart's own ACME
stays off: its challenges would need the gate's ports, or a second copy of the DNS token.

**In the code:** `core/mail/sync.go` (`syncCertificate`), `app/certswitch.go` (`also`),
`app/mail.go` (`mailCerts`).

## DNS is kept by AutoPanel

**Decided:** every record a mail domain needs is published to its zone by the core, through the
sealed Cloudflare token, and kept in step every hour and after each change:

- MX, SPF (`v=spf1 a:<mail host> -all`), DMARC with AutoPanel's policy (`p=quarantine` at first),
  TLS reporting, the SRV records for the ports it serves (IMAPS, submissions and submission), each
  DKIM key's record when its rotation says so, and the mail host's own A record and SPF.
- Not published: what needs Stalwart's own HTTPS, which the gate does not route to it (MTA-STS,
  autoconfig, autodiscover, JMAP, CalDAV and CardDAV), and POP3.
- **Only its own records:** each record AutoPanel publishes is kept in the store with the provider's
  id, and only those are ever changed or deleted. A record of the same name and kind that AutoPanel
  did not write (another provider's MX, a DMARC record already there) is never touched or given a
  sibling: the record shows `different` until the administrator takes it over
  (`mail.records.takeover`). A second MX would split the domain's mail, and a second DMARC record
  makes DMARC fail everywhere.
- **SPF is merged, not replaced:** taking an SPF record over adds `a:<mail host>` to it before its
  `all` term, refusing a merge past SPF's limit of ten DNS lookups.
- **With no token,** every record is shown with its value to publish by hand (`manual`). The panel
  lists the mail host's own records (its address and SPF) as a last row beside the domains, since
  they too are entered by hand then.

**In the code:** `core/mail/dns.go` (`served`, `keep`, `takeover`, `mergeSPF`),
`internal/cloudflare`, `app/mail.go` (`mailDNS`), `store/mail.go`.

## DKIM is rotated by AutoPanel

**Decided:** Stalwart makes no DKIM key on request, and rotates its keys itself only when it
publishes DNS itself. So the core runs the rotation, a pair at a time (Ed25519 and RSA 2048, each
its own selector, `ap<year><month>e` and `…r`):

1. It makes the keys and hands them to Stalwart, not yet signing.
2. It publishes their records.
3. Once the records have had ten minutes and public resolvers answer them with the right key, it
   has Stalwart sign with them, and stop signing with the pair before.
4. The old pair's records stay published for a week, for mail in flight, then go with their keys.
5. Ninety days on, the next pair starts.

A domain signs nothing until its first pair's records resolve, so no mail is signed with a key no
receiver can find. With the DNS by hand the rotation runs the same way: a new pair is made every 90
days and waits, the old one signing, until its records are entered and resolve. Each key's step is kept in the store, so a restart carries on from it. The
private keys are in the core's memory only to be handed over: they are Stalwart's to keep.

**A pass withdraws only what it is told to.** Each hour a pass keeps every owner's records:
each mail domain's, and the mail host's. It withdraws only for a named reason, and there are three:

- a DKIM key's record, when a rotation that ended well no longer names the key;
- a record of a kind this build no longer publishes, which a release names in the code
  (`noLongerPublished`);
- under the mail host's name, when the domains were read and the host is none of them, every record
  of a kind that is not the host's own (its A and its SPF): such a record was a domain's, when the
  host was one, and that domain is gone. A domain of the host's name removed leaves the host's two.

And one record is let go rather than withdrawn: the host's A, when the host's address was read and
there is none to give (no global IPv4, or several). AutoPanel forgets that it published it and
leaves it where it is, as it is, for the administrator, and says so once. Only when the address
could not be read is the A kept as published.

Every other record AutoPanel
published is kept, as it was published, when the pass did not give it: the mail server's zone
answered short of it, the rotation of the keys failed, a read failed, or the mail host has a
domain's name. The pass says so, a line a record among its errors, and the line goes with its
reason. Withdrawing anything else is for a removal someone asked for: a domain's, or mail's.

Until then a pass took "not given" for "no longer wanted": a rotation that failed withdrew the
domain's DKIM records, a zone answered short of the MX withdrew the MX and with it the domain's
incoming mail, and a mail host named as a domain withdrew that domain's records under the same
owner. A mail host named as one of mail's domains is kept with that domain, in one keep: its
address joins the domain's records, and its own SPF is not wanted there.

Records are matched by name and kind, as keep matches them: a TXT at a key's name that is no DKIM
key neither stands for the key's record nor is published as AutoPanel's. A merged SPF kept so
stays merged. A pass wants one record a name and kind, the first given: Stalwart's zone file lists
the host's SPF and its domain's at one name when the host is the domain, and both would have been
published.

**In the code:** `core/mail/dkim.go` (`rotate`), `core/mail/sync.go` (`syncAll`, `sayKept`),
`core/mail/dns.go` (`wanted`, `noLongerPublished`, `keepHost`, `handOver`), `core/mail/module.go`
(`domainRemove`), `host/mail/host.go` (`ResolveTXT`, `PublicIPv4`);
`core/mail/sync_test.go`.

## Mail apps sign in with app passwords

**Decided:** every device signs in with an app password of its own, made by Stalwart at AutoPanel's
request (`x:AppPassword`; its API generates the secret and refuses one supplied). The secret is
shown once, with the settings a mail app needs, and is in no store, log or audit entry of
AutoPanel's. A mailbox's own password is one nobody knows: 32 random bytes, hashed and forgotten,
so mail apps sign in with app passwords only. The provider makes it, in the form its server stores
a password (for Stalwart, argon2id at golib's least cost: no one can guess 256 bits, and Stalwart
pays the cost at every failed sign-in). Mailboxes made with a typed password keep
it until Lock password.

**Kept only once the device is set up:** a new app password expires ten minutes after it is made;
Done clears the expiry. Escape, a closed panel or a lost connection leaves it to expire, and
Cancel revokes it. Stalwart enforces the expiry itself, so it holds with the core down; the hourly
pass destroys expired ones, which otherwise count toward the account's limit.

- **Where the expiry is shown to hold:** at IMAP and SMTP submission, the only sign-ins the mail
  stack publishes. Stalwart also accepts app passwords at POP3, ManageSieve and HTTP Basic; the
  stack publishes none of them (its HTTP port is on loopback, for the core alone), so they are not
  tested. A deployment that publishes one must test the expiry there first.
- **Only AutoPanel's own pending ones:** an app password is pending when its expiry is no further
  off than a new one's ten minutes. One given a later expiry with Stalwart's own tools is listed
  with that date, and Done never clears it.
- **Not the administrator's:** the hourly pass skips Stalwart's administrator account. It is
  AutoPanel's way in, Mail never changes it, and AutoPanel makes no app password for it.
- **The audit log** names the address, the device and the app password's id; the secret is in no
  parameter.

**What Stalwart does that the code relies on** (tested against v1.1.0, and by the conformance suite
against the pinned v1.4.0):

- The secret is `app_` and 36 of `[a-z0-9]`. AutoPanel refuses one under 128 bits or with fewer
  than 12 different characters, and revokes it: a weakened generator stops the feature. The bits
  are an estimate: the length times log2 of the size of the alphabet the characters come from
  (lower case, upper case, digits, and each other character seen). It catches a secret that is short or
  repeats a few characters. It cannot tell a patterned secret from a random one of the same
  length and alphabet. If the revoke fails, the weak one still stops at its ten-minute expiry.
- The user name is the full address: a bare local part signs in only to the default domain's
  account.
- **An expired app password whose expiry is cleared works again.** So keep reads it first, and
  destroys one within five seconds of its expiry instead of keeping it.
- **App passwords are entries of the account's `credentials` map**, beside its password. Replacing
  the map deletes them all (and two-factor's `otpUrl`). So a password change patches the password
  entry's `secret`, found by its `@type`, and a quota change patches `quotas/maxDiskQuota`; neither
  ever sends a whole map.
- The limit is 5 app passwords unless `quotas/maxAppPasswords` says otherwise; AutoPanel sets 20.
- Stalwart keeps no last use of an app password, so the list shows the device and when it was made.

**Copy, cleared on close:** Copy password puts the secret on the clipboard through the terminal
(OSC 52), for a mail app on the computer the panel is used from; the panel holds the secret only
while the dialog is open. Closing the dialog, by Done or Cancel, empties the clipboard if Copy was
used, without reading it first: a terminal asked to read the clipboard may ask the user or refuse,
and the dialog says closing empties it. A clipboard manager's history is beyond the panel's reach.

**No expiry, no address limits:** a device far away whose app password expired could not be set up
again without someone there; phones move between networks. Revocation is the control.

**In the code:** `core/mail/apppassword.go` (the verbs, the strength check, the sweep),
`sdk/stalwart/server.go` and `jmap.go` (`AddAppPassword`, `KeepAppPassword`, `RevokeAppPassword`, `SetSecret`),
`internal/ui/apppassword.go` (the dialog and its QR code).

## An account can be disabled, and has aliases

**Decided:** `mail.account.set` disables an account or enables it again, and replaces its aliases.

- **A disabled account signs nothing in,** by its password or any app password, over any protocol. It
  keeps its mail, its app passwords and its aliases for when it is enabled again. The mail server's
  administrator, AutoPanel's way in, is never disabled through Mail.
- **A disabled account sends nothing on.** Its forwarding is paused and goes on when it is enabled; what
  came in meanwhile stays in the mailbox and is not sent on later. Somebody who has left would else go
  on getting the mail at an address of their own. AutoPanel's script is switched off and named
  `autopanel-forward-paused-…`, which tells it from one that somebody switched off in the mail server. The
  sign-in is stopped first; when the forwarding cannot be paused that is said, and disabling again does
  it.
- **A script of the owner's own stops with the account too,** for it may send mail on. It is switched off
  and not changed. A note beside it, a script that is never active, says which one it was: enabling
  switches on that one and removes the note. One that its owner had off stays off, and one that somebody
  switched on meanwhile is left.
  - A note is known by its text, byte for byte, and not by its name, which an owner could give a script of
    their own to keep it from being switched off. What is no note is the owner's: it stops with the account
    when it is active, and is never removed.
- **A mailbox that was disabled before v0.2.25 forwards on,** for disabling stopped the sign-in alone then,
  and somebody may have meant it so. Which ones do is written down once for a mail server, before anything
  is paused, in one setting (`mail.still_forwarding`, by the server's ids), and is no guess afterwards. One
  that cannot be read then is written down too: nothing of it is stopped, and it holds up no other.
  Enabling one, disabling it again, setting its forwarding or removing it ends that.
  `mail.account.list` answers `forward_still`.
- **An alias is another address that delivers to the account:** an address of one of mail's domains,
  given once, and never an account's own address or another account's alias. The aliases are given
  as a whole and checked before anything changes, so a refused change changes nothing. An address
  that is an alias cannot become an account. An account has at most 20.
- With Stalwart, disabling takes the `authenticate` permission from the account's own permissions
  (Stalwart has no other switch), and gives it back on enabling; any other permission of the
  account's own is kept. Proved by the provider's conformance suite against a real Stalwart: a
  disabled account's app password is refused over IMAP.

**In the code:** `core/mail/module.go` (`accountSet`), `core/mail/provider/provider.go`
(`SetDisabled`, `SetAliases`), `sdk/stalwart/jmap.go`, Mail › Accounts in the panel.

## The outgoing queue is summed, and read at most twice a minute

**Decided:** `mail.queue` answers what waits to leave the mail server: how many messages, how many
of them a recipient's last attempt failed for, when the oldest was queued, and the failing ones,
oldest first, each with its sender, a recipient, its attempts and the server's reason.

- **Bounded:** at most 200 messages are counted (`more` says there are more), 20 failing ones
  are answered, and a reason is cut at 160 bytes. What another server said is made printable: a
  control character is a space.
- **The mail server is asked at most every 30 seconds,** whoever asks: the core keeps the last
  answer for that long. A failure is never kept, so the server's recovery shows at the next call.
- **It names senders and recipients,** so the read-only role does not see it (the verb is
  Sensitive). `mail.status` answers how many records are not ok for each domain, which every
  role sees.
- **Nothing is counted that the server does not keep:** there is no "delivered today". Stalwart
  has those figures only as telemetry.
- With Stalwart: `x:QueuedMessage/query` and one `x:QueuedMessage/get`; a recipient is failing
  when its status is a temporary or a permanent failure.

**In the code:** `core/mail/module.go` (`queue`), `core/mail/provider/provider.go` (`Queue`),
`sdk/stalwart/queue.go`, the Mail widget (`internal/ui/widgets.go`).

## Forwarding is one Sieve script, which AutoPanel writes

**Decided:** `mail.account.set` with `forward: {to, keep}` has an account's mail sent on to
addresses outside mail's domains. Stalwart has no forwarding field: AutoPanel writes one Sieve
script into the account, named `autopanel-forward`, and makes it the active one.

- **The script is generated, never typed,** and is one fixed shape. It is read back only as that
  shape, byte for byte: a script someone changed by hand is not AutoPanel's.
- **A script AutoPanel did not write is never changed.** When another script is the account's
  active one, or the one of AutoPanel's name was changed, forwarding is refused and
  `mail.account.list` answers `forward_other`. A person's script may hold filing or vacation
  rules that AutoPanel could neither merge nor restore.
- **An address** is a mail address with a dotted domain that is none of mail's own (inside them,
  an alias does it) and no address literal. It reaches the script only inside a quoted string,
  and one with a quote, a backslash, a space or a control character is refused twice: by the
  verb, and by the script's own writer.
- **Spam is not sent on:** the script forwards only what the server did not mark as spam
  (`spamtest`). Forwarded spam is sent by us. A message marked as spam stays in the mailbox, also
  when no copy is kept.
- **As many addresses as the server runs redirects for, at most 5.** Stalwart runs one redirect
  a script unless its limits are raised (`maxRedirects`, `maxOutMessages`), and says nothing
  when it drops the rest. So the figure is read from the server each time, more is refused
  (`mail.too_many_forwards`), and when it cannot be read nothing is set. AutoPanel does not
  raise the limit: it is the whole server's, for every user's script, and needs a restart.
- **What a recipient sees** (measured against Stalwart v1.1.0):
  - the envelope sender is the forwarding account's own address, so the recipient's SPF check is
    of our domain, and a bounce comes to the account, never to the original sender;
  - the message is not changed, so the original sender's DKIM signature still verifies; headers
    are added above it;
  - no ARC seal is added. A message from a domain with a strict DMARC policy and no DKIM
    signature is therefore refused by a strict recipient.
- **What cannot be sent on is reported to the mailbox.** Stalwart reports a redirect that failed only when
  the script asks for it (`:notify "FAILURE,DELAY"`, RFC 6009); the script did not until v0.2.24, and such
  a message was lost without a word. The report has the message's header lines, not its text.
- **A message with no sender on its envelope is not sent on,** with a copy kept or not: a delivery
  report, a read receipt, most automatic answers. What is sent on leaves with the mailbox's own address
  on its envelope, so the report of a dead address, sent on to it, would fail as the mailbox's message
  and be reported again, without end.
- **A script of the earlier shape is still AutoPanel's,** and the first pass after an upgrade writes it
  anew (`RenewForward`), once in a run of the core.
- **A loop ends:** the server stops a message at 50 `Received` headers. AutoPanel forwards only
  outside, so a loop needs another server, which has a limit of its own.
- **`mail.account.list`** asks the server once an account how it forwards. When that cannot be
  read the account is still listed, with `forward_max` 0.

**In the code:** `sdk/stalwart/forward.go` (the script, JMAP for Sieve), `core/mail/module.go`
(`forwardTo`), `core/mail/provider/provider.go` (`SetForward`, `Forward`), the provider's
conformance suite, Mail › Accounts in the panel.

## What AutoPanel cannot set

**Decided:** two things decide whether a host's mail is accepted, and neither is AutoPanel's to
change: the reverse name of the host's address, which is the hosting provider's record, and the
way out to port 25, which the provider may block. The hourly pass reads both and changes neither;
**System → Host checks** says when one is wrong, with what to ask the provider.

| Check | When | Severity |
| --- | --- | --- |
| `mail-ptr` | the host's one public address does not resolve back to the mail host | notice |
| `mail-port-25` | no connection out to port 25 gets through | alert |
| `mail-loopback-rule` | the rule that keeps other local programs off mail's ports was missing or changed, and was loaded again | notice |
| `mail-loopback-rule` | that rule could not be loaded, or could not be looked at: the ports may be open to local programs now | alert |
| `mail-cpu` | this processor cannot run the mail server | alert |

- **The reverse name** is asked of public resolvers, for the address the mail host's A record is
  made from. A lookup that fails says nothing: only an answer that is wrong is a finding. A host
  with no one public address is not judged.
- **The way out** is tried by one connection to port 25 of a large mail provider's server, which
  is closed after its greeting; nothing is sent. While it fails it is tried at every pass; once it
  works, once a day. It is made from the host, not from the mail server's container: it finds a
  provider's block, which is the common fault, and not a fault of the container's own network.
- **`mail-proxy-trust` (an alert): the mail server no longer reads who connects.** The mail
  server learns each client's address from the header the gate writes in front of a connection,
  and trusts it only from the gate. If that trust is lost (a setting changed, a new version), the
  server takes every client for the gate: its limits and records by address mean nothing. The gate
  finds this out without a log to read: after each change of its streams and every hour, it
  connects to the two ports where the server speaks first (SMTP and submission) and sends nothing.
  A server that wants the header stays silent; one that greets has stopped wanting it.
  - Only the gate can make this probe: the loopback rule lets no other user reach those ports.
  - It shows that the header is still required. It does not show what the server then does with
    the address in it.
  - A port that cannot be reached is not judged.

**In the code:** `core/mail/sync.go` (`syncReachability`, `Findings`), `host/mail/host.go`
(`ReverseNames`, `SMTPOut`), `host/gate/stream.go` (`probe`), `app/checks.go`.

## A member's mailbox is a join

**Decided:** `mail.account.join` (`mail.admin`) joins one user of AutoPanel to one mail account,
and `mail.account.unjoin` ends the join. One mailbox a user, and one user a mailbox. A
join says whose a mailbox is, and makes the app password by which the mail page will open it for
that user (webmail's way in, below). The page itself is a later step.

- **A join is a row** (`mail_box`): an id of its own, the user's id, the mail server's id of the
  account, the address it had when it was joined, the row's state and its generation. The user is
  held by id, not by name: a user made again under an old name is another user.
- **A join's id is made by the store with the row, at random, and never given twice.** A join
  ended and made again for the same user and the same account is another join. It begins at the
  first generation again, so the user, the account and the generation would not tell the two
  apart: what was read of the first would change the second. The id does. Every write names it,
  the lists give it, and an end may name it.
- **The store and the mail server cannot commit together, so a join is journaled.** Its row says how
  far it got: `joining`, `joined`, `ending`, and `broken`. Every write of a row names the join, by
  its id, and the generation it read, and one that finds another changes nothing. An end left
  half made is finished by the next pass, or by asking for it again.
- **A `broken` join opens nothing, and is an administrator's to end.** The lists say it at once of a
  join whose account has another address now than the one it was joined at; the pass that checks
  each join writes it (webmail's way in, below).
- **Three removals wait for a join to be ended first:** a joined user's (`auth.has_mailbox`), a
  joined account's (`mail.account_joined`) and mail's own, while any join exists, whatever its
  state (`mail.has_joins`). Ending a join has work to do at the mail server, and none of
  the three would be left to finish it. Mail's removal asks the store and not the mail server, so a
  join whose account is already gone there stops it too.
- **Who reads what.** `mail.account.list` is every role's that reads mail, and says of each account
  only that it is joined (`join`, the state, and `join_id`, the join's id). Whose it is, is
  `mail.account.joins` (`mail.admin`), which gives each join by the same id: a user's name is not
  the mail role's to read, nor a viewer's.
- **The joins are listed from AutoPanel's own record,** so they are found with the mail server
  down. A join stops its user's removal and mail's, and before this step neither depended on the
  mail server: it must not be the mail server that says which join is in the way. When the server
  answers (`checked`), a join whose account it no longer lists is marked `gone`, and one whose
  account has another address has that address (`now`).
- **An end names its join by its id or by its user** (`mail.account.unjoin {id?, user?,
  address?}`). The id names one join for good: an end that names a join read a moment ago ends
  that join or nothing. A user has one join at a time, so the user's name names it too. Neither
  asks the mail server anything.
- **An address alone does not always name a join, and what the mail server would say is never
  guessed.** An account removed at the mail server and made again at the same address is another
  account, and each may have been joined in its time; an account may have another address now.
  With the address alone, a mailbox the mail server has there now is the one meant: its join is
  ended, and when it has none nothing is (`mail.no_box`), though another account was joined at
  that address before it. That older join is another mailbox's, which may be gone or live on at
  another address, and is named by its user or its id. Only with no mailbox there is the one
  join that was made at that address meant; two are not chosen between. When the mail server
  does not answer, the end is refused and the user asked for (`mail.box_which`): the same
  request would otherwise end one join with the server up and another with it down.
- **An end closes the join at once, and undoes it when the mail server answers.** Its first write
  makes the row `ending`, and from there the join opens nothing. The app password it made is
  destroyed next, and the row last. With the mail server not answering, the end says so
  (`mail.box_ending`) and the next pass finishes it. A join whose account is gone there, or has
  another address now, is ended all the same, and the account and its mail are not touched by it.
- **A join and a removal of its user at the same moment end in words an administrator can act
  on,** on both stores. The join holds the user's row until its own is written, and a removal
  takes that row before it reads what the user owns. So the removal waits and is refused as a
  joined user's removal is, or the join waits and finds no user. Were the row taken only at the
  removal's delete, the removal would pass its look before the join committed, and end on the
  database's own refusal.
- **A join, its end, an account's removal and mail's removal are one at a time** in the core, so an
  account is not removed while it is being joined. Mail's removal holds that turn from its look
  for joins to the drop of its rows; a join asked for meanwhile waits for it, and then finds mail
  not set up.
- **In the panel a join with no mailbox beside it is a row of its own,** after the accounts: one
  whose mailbox the mail server no longer lists, and every join when the accounts cannot be read.
  Another mailbox may have been made at the same address since. Nothing but **User…** applies to
  such a row: Remove, Disable and the rest would act on the mailbox that has the address now.
- **The panel puts a join beside an account only by the join's id,** which the daemon put on the
  account's row from one look at the mail server. The accounts and the joins are two reads, and
  an address may be another account's between them. A join no listed account names stands
  alone. An end from the panel names the id it was shown, so it ends the join that was on screen
  or nothing.

**In the code:** `core/mail/box.go`, `core/mail/join.go` (`join`, `unjoin`, `pick`, `joins`),
`store/mail.go` (`BoxJoin`, `BoxStep`, `BoxEnd`), `store/users.go` (`RemoveUser`, `takeUser`,
`ownsNothing`), migration 000014, Mail › Accounts › **User…** in the panel
(`internal/ui/mail.go`: `pairJoins`, `noAccountAt`); `TestAJoinIsOneUsersAndOneMailboxs`,
`TestAJoinAndARemovalOfItsUserAtOnce`, `TestAJoinedMailboxIsNotRemovedAndNeitherIsMail`,
`TestTheJoinsAreListedWhateverTheMailServerDoes`, `TestAnEndNamesItsJoinExactly`,
`TestAnEndByAddressDoesNotGuessWhatTheMailServerWouldSay`, `TestAnEndByItsIdEndsThatJoinOrNothing`,
`TestAJoinAndARemovalAreOneAtATime`, `TestAJoinWithNoMailboxIsARowOfItsOwn`,
`TestAJoinIsItsAccountsOnlyByItsId`.

## Webmail's way in

**Decided:** a joined mailbox is opened by one app password of its own, made with the join. The
mail server holds it to what reading and sending need, takes it from this host alone, and ends it a
day after it was made, whatever AutoPanel does. A pass replaces it from its 18th hour. No page uses
it yet.

**Why not the person's session:** a session's end cannot be ordered with the mail server's own
state, and an app password for each session would leave one behind wherever a sign-out was missed.
One a mailbox has one owner, the join's row, and an end the mail server gives.

- **What it may do** is a use the provider names (`provider.UseWebmail`), and the SDK says in the
  mail server's own terms. It signs in to neither IMAP nor SMTP, makes no other app password, and
  reads or changes nothing of the account's settings.
- **The secret is sealed with the row's generation and the app password's id.** It is handed over
  only for the row it was made for. A step that is between its writes hands over nothing.
- **An app password is made in two places only:** in the join's own call, right after the
  administrator's reading of the account; and in a replacement, right after the proof.
- **The proof** that an account is still the one that was joined: it has the row's address, is no
  administrator's, and holds the app password the row names, by the join's own id, ended or not. The mail server keeps an
  ended one until it is destroyed, so a host that was down for days finds its joins. Without the
  proof the join is `broken`, and nothing is made for it: an account made again at the same address
  may be another person's. A mail server that does not answer proves nothing and breaks nothing.
- **A join whose own call did not finish is `broken`** at the next pass. It is not finished for the
  administrator, who ends it and joins again. A join made before the app password existed has no
  proof either, and is treated the same.
- **A replacement makes the new one beside the old, and destroys the old last,** so the account
  holds the one the row names wherever it stops. The account's limit is raised to hold the two
  beside a person's.
- **One step at a time:** a join, a check with its replacement, an end, and an account's or mail's
  removal hold one lock, their calls to the mail server included. A hand-over takes no lock. It
  reads the row first and last, and the last reading decides: a step that wrote the row meanwhile
  refuses it.
- **A late replacement is said** in the pass's errors (`mail.status`), with the hours left, and once
  the app password has ended, that the mailbox's page is unavailable.
- **Mail › Accounts does not show it:** it is not listed, kept or revoked there, a person's app
  password may not take its name, and the sweep of ended app passwords passes over it.
- **It is known by what the mail server holds it to, not by its name alone:** it is scoped, and its
  description is the way in's words and a join's id. A person could once give a device any name, so
  an app password that only has the name is a person's: listed, kept and revoked as any other.
- **A person's twenty are counted by AutoPanel,** without the way in's two. The mail server's own
  limit has room for all of them, so a person's twenty-first would take the place a replacement
  needs.

**What this does not do:** a request already handed the secret goes on with it until the mail server
refuses it, which it does as soon as the app password is destroyed.

**In the code:** `core/mail/way.go`, `core/mail/join.go` (`join`, `unjoin`),
`core/mail/apppassword.go`, `core/mail/provider/provider.go` (`Use`, `Scope`,
`AddScopedAppPassword`, `Account`), `sdk/stalwart/server.go` (`webmailAllows`), `store/mail.go`
(`BoxOf`); `TestAJoinStoppedAnywhere`, `TestAReplacementStoppedAnywhere`, `TestAnEndStoppedAnywhere`,
`TestTwoStepsThatMeet`, `TestAHandOverMetByAStep`, `TestTheWayInOverADay`,
`TestALateReplacementIsSaid`, `TestAJoinWithoutItsProofIsBroken`,
`TestAWayInIsNoPersonsAppPassword`,
`TestAPersonsAppPasswordByTheWayInsNameIsAPersons`,
`TestAPersonsAppPasswordsLeaveTheReplacementItsRoom`, and the conformance suite's `AScopedAppPassword`.

## The mail page's process

**Decided:** a member's mailbox is read for the browser by a process of its own, `autopanel --mail`,
as a user of its own. The gate passes it `/v1/mail/` of the application host. For every request it
asks the core whose mailbox the request is for, on a socket only its user reaches, and is handed that
mailbox's app password for that request alone. The page is a section of its own, below.

**Why a process of its own:** it reads what strangers send. The gate holds every connection of the
host, and the core every key; neither should parse a message.

- **It decides nothing.** The core checks a request as it checks a session's call: this host and an
  address it admits, a live session, a user who need not change a passphrase first, and for an
  operation the page's own origin and the second token. Then it hands over that user's mailbox. No
  request names an account, and one that tries is refused.
- **It keeps nothing:** no session, no credential, no mail; only the counts of its limits, by a hash
  of the session's cookie.
- **An operation is a POST** with the second token, reads included. Two things are a GET with the
  cookie alone, because a frame and a download carry no header: a message's HTML, and a file or the
  message as received. They change nothing, and are refused when the browser says that another site
  asks, or for the HTML that no frame does.
- **A message's HTML is cleaned and framed.** What `CleanHTML` keeps is kept, but no image and no
  style that names an address: nothing is fetched by itself. A link opens a tab with no opener and no
  referrer. The answer's own policy runs and loads nothing, whatever the cleaner missed.
- **A message is cleaned token by token, and no tree of it is built.** A parser's tree is not bounded
  by its source: it opens every formatting element left open again in each block that follows, so
  40 KB of such HTML allocated 341 MiB. Read by token, a message costs memory of the order of its own
  size. An element that is dropped and never ended drops what follows it.
- **The copy is what a browser makes of it:** what a parser would close by itself is closed, the parts
  of a table it would add are written, and an end tag ends nothing outside its cell. So the message
  does not grow in the member's browser either, and a list or a table without end tags keeps its
  shape.
- **One message does not hide a page of the list.** The mail server can cut a body and no header, and
  a sender may name thousands of recipients. A list too large for an answer is asked again in halves,
  and a message too large alone is listed without its headers.
- **Who asks is known before what is asked is read,** and a place among the calls is given back when
  the answer is ready, not when the browser has taken it. The answers that wait are counted by their
  bytes: 4 MiB a session, 12 MiB in all.
- **A file is a download,** under its sender's name with every byte that could end a header or name a
  path taken out, and never of a type a browser would show.
- **It can reach** the mail server on loopback, the gate's socket and the core's, and nothing else:
  its unit denies every other address, and the store, the keys and the other sockets are out of its
  sight.
- **Who a message is from is written here,** as the mailbox's own address, and not left to the
  [mail server's rule](#who-is-signed-in-sends-under-their-own-address) alone. A request that names one
  is refused.
  A draft another program wrote is sent only when it is from that address alone, with no `Sender`
  and no `Reply-To`; else it must be saved here first, which writes it anew.
- **What a browser sends is checked before it is a header:** an address is one address and nothing
  else, and no line holds a line's end.
- **Sending and filing with the sent messages are one act of the mail server's.** Asked again, when an
  answer was lost, the message is a draft no more and is not sent twice. When it went out and could
  not be filed, the draft's mark is taken off by itself, and if that fails too the answer says so. One send of a mailbox runs
  at a time, and a browser that goes away does not cut it short.
- **Sent means that the mail server took it for somebody.** The server makes a submission also of a message
  it takes for nobody: a mailbox that is not there, or its own limit on how much one domain sends one
  person in an hour, stands only in the submission's status, and no bounce comes. So the status is
  read after each send. One that went to nobody is a draft again; of one that went to some, those it
  did not go to are named. What another host refuses later comes back as a message.
- **Deleting moves to the trash;** from the trash, for good.
- **Bounds:** 300 requests a minute from one address at the gate, apart from the API's own rate; a
  request 16 KiB, a draft 256 KiB, a file to attach 18 MiB; 50 recipients a message, 30 messages
  an hour a mailbox, 25 MiB a message; 120 requests a minute a session; two transfers at once a session and
  eight in all, each ended when no byte moves for 30 seconds; three operations at once that hold an
  answer of the mail server's, each at most 2 MiB; 256 KiB of a message's text and 1 MiB of its HTML,
  from eight parts, more being cut and said so; a download 50 MiB; the process 64 MiB.
- **The kernel keeps little of a connection to the mail server:** 128 KiB each way is asked for. What it
  keeps is the process's memory, and left alone it grew to some megabytes a transfer where one end is
  slower than the other: eight of them ended the process.
- **The core runs it** once mail is set up, while the applications have a host, and stops it
  otherwise.

**What a process that was taken over could do:** read and send as the members whose requests it
answers meanwhile, from this host, until each app password ends, a day after it was made. It can make
no other, and signs in to neither IMAP nor SMTP.

**In the code:** `host/webmail` (`ask.go`, `server.go`, `write.go`), `app/mailauth.go`, `app/mailunit.go`,
`core/mail/provider/mailbox.go`, `sdk/stalwart/mailbox.go`,
`sdk/stalwart/mailbox_write.go`, `core/site/cleanmail.go`,
`host/gate/apps.go` (`serveMail`), `deploy/autopanel-mail.service`; `TestAMailboxIsItsSessionsUsers`,
`TestAGetIsThisPagesOwn`, `TestCleanMailIsBoundedByItsSource`, `TestCleanMailIsWhatABrowserMakesOfIt`,
`TestAnswersThatWaitAreCounted`, `TestAPageOfCrowdsIsNotKeptWhole`, `TestOneMessageDoesNotHideAPage`,
`TestASlowBrowserHoldsNoPlace`, `TestWhoAsksIsKnownBeforeTheBodyIsRead`, `TestWhatAStrangerSentIsNeverThisHostsPage`, `TestCleanMail`,
`TestADraftIsCheckedBeforeItIsWritten`, `TestASendIsOneAtATimeAndCounted`,
`TestAStalwartMailboxIsWritten`,
`TestTheBoundsOfASession`, `TestEveryCallIsOfTheMailboxsOwnAccount`,
`TestTheMailboxsPathsGoToTheMailPage`, `TestTheMailPagesUnit`.


## The mail page

**Decided:** a message opens beside the list, and one is written in the same place. On a narrow
screen one of them shows at a time. It is part of the one bundle of the applications, under their
policy, and is offered to a user with a mailbox joined to them.

- **A draft is saved one save after another,** each in place of the one before. A change made while one
  is under way is saved after it. Sending waits for the last one, so what goes out is what is on
  the screen.
- **A send whose answer was lost is asked again with the same draft.** The mail server knows it as sent
  already, and the page says so. What was typed after it went out becomes a new message.
- **Nothing typed is thrown away by a failure:** a full mailbox, a server that stops or a session that
  ends leaves the text in the page, and the sign-in comes over it. Another person who signs in
  there gets a page made anew.
- **The text comes first, and the layout as it was sent on request,** in a frame with no scripts and no
  origin of its own. A message with no text at all shows its layout at once, in the same frame.
- **A page's calls are good for the person it was made for, and for nobody after them.** Another can sign in
  over an ended session before the page behind is taken down, and what that page still saves would
  go into their mailbox. So a page has the session through a handle of its own, the only way to ask
  anything, and it refuses once the person is another.
- **Signing out keeps what is being written first.** When it can't all be kept, the page says so, and
  signs out when asked again.
- **The form can't be written in while it is kept or sent:** the words would be in neither.
- **A message that is passed on goes along whole, as a file, when its text and its files don't hold all of
  it:** it has a layout and no text, or more text or files than are read. The form says so. The lines that
  name its blind copies are taken out by the process, for what a member sent is kept with them.
- **An answer stays in its thread** when its draft is gone on with, and when what it answers is deleted
  meanwhile.
- **No name turns the direction of what stands beside it:** the marks that do are taken out of names,
  addresses and files' names, and each is shown by itself.
- **A full mailbox and one that may not send are errors of their own:** the member can mend the first
  and not the second.
- **A message that is gone already counts as deleted,** so that two open pages do not argue.

**In the code:** `apps/src/mail` (`box.js` the lists, `draft.js` a draft's life), `host/webmail`.

## Removing mail

**Decided:** `mail.remove` (`mail.admin`) takes mail down, each step one that asking again
finishes. It is refused while a mailbox is joined to a user (above). The accounts are checked
while the server still runs: a removal is refused while mail has accounts, and once its stack is
gone the check was passed. Then, in order:

1. the gate's mail streams go off;
2. mail's firewall rules are closed, each through the lockout guard;
3. the stack is removed, and with `purge` its mailboxes too;
4. the loopback rule, the definition, and the DNS records AutoPanel published for each domain, the
   mail host, and any domain removed before whose records are still to withdraw;
5. the settings;
6. last, the record that says mail is set up.

The server's API key and its administrator stay unless `purge` is given, since its data stays too.
With it they go. A set-up after a removal begins a new server either way, and **what is sealed of the one
before is replaced then**: the data that was kept is opened by nothing AutoPanel holds from there on.
The set-up asks the server. One that refuses the administrator, also after a start, and prints at its
starts the one-time password of a server that was never set up, is set up as new; a key it refuses is
made anew. `services.remove`
refuses the mail stack: removed from Services, it would leave mail's record, loopback rule and
firewall rules behind.

**What is withdrawn is what the store names.** A record AutoPanel created is named there until it
is withdrawn; the last step drops those rows, so each record is withdrawn first. A domain whose
records were all published by hand has none, and its zone is not asked for: mail set up with no
token is removed with no token, and a domain in a zone the token does not reach does not keep
mail from being removed. An SPF record AutoPanel only added itself to is left as it is, so
forgetting it takes no DNS.

**A removal that cannot withdraw a record is refused.** Mail's rows stay, so asking again
finishes it:

- With records to withdraw and **no DNS token**, it is refused before anything is taken down
  (`mail.records_published`): mail keeps running while a token is found. The same answer comes
  from the withdrawal itself, should the token go between the two.
- With **the vault locked**, it is refused with `mail.locked`, and not as having no token: the
  DNS client cannot read its token then and answers as it does with none, but a token may be
  sealed, and unlocking is all it takes. Saying "no token" there would send an administrator to
  `leave_records`, which leaves every record.
- A DNS provider that fails is met at the withdrawal, after the stack is gone. Asking again once
  it answers finishes the removal.

**Told to leave records, the removal goes on.** A token can be gone for good, and a zone can
leave the account: without a way out, such a host could never remove mail. `mail.remove` with
`leave_records` is that way out, and it is asked for in so many words, never assumed:

- it still withdraws every record it can, asking the provider for each by itself: one record the
  provider will not delete does not keep the others of its domain from being deleted;
- each record it could not confirm withdrawn is in its answer (`left`: the type, the name and
  the value) and in the core's log, since the rows that named it are dropped with the rest. "Not
  confirmed" is the most it knows: with no token, or a zone it cannot reach, nothing was asked,
  and such a record may be gone already;
- a record that was changed since AutoPanel published it is left too, and is in the same answer
  as it is now. That is so in any removal of mail, told to leave records or not: it is not a
  record the removal could not withdraw, it is one that is no longer AutoPanel's to withdraw;
- from then on those records are the administrator's to look for and delete at the DNS provider.
  AutoPanel no longer knows them;
- only the provider's failures are passed over. If the store fails, the removal stops with that
  error and mail's rows stay: a record deleted at the provider whose row could not be forgotten
  is not answered as left.

**Why an option and not the default:** a record left published is a stranger's later, when the
name or the address behind it is someone else's. Leaving one is a choice somebody made, with the
list in hand.

**In the code:** `core/mail/module.go` (`remove`, `withdrawOrLeave`, `RemoveAsk`, `Removed`),
`core/mail/dns.go` (`published`, `tokenless`), `core/services/module.go` (`RemoveOwned`), `store/mail.go` (`Drop`);
`TestMailIsRemovedWholeAndOnlyByMail`, `TestRemovingMailIsRefusedWhileItHasNoTokenToWithdrawWith`,
`TestATokenGoneWhileMailIsRemovedLosesNoRecord`, `TestRemovingMailNeedsNoDNSForWhatItDidNotPublish`,
`TestMailIsRemovedWithItsRecordsLeftWhenItIsToldTo`.

## Repairing access

**Decided:** when the API key AutoPanel signs in to Stalwart with no longer signs in (revoked in
Stalwart's own UI, or a backup of either side restored from before it), `mail.repair.check`
(`mail.admin`, a read) says which case it is, by trying, and changes nothing; `mail.repair` repairs
it with the least power that works. Mail keeps flowing meanwhile, and nothing of mail's data is
touched: no account, domain or message.

| Case | What tells it | The repair |
| --- | --- | --- |
| `ok` | the key signs in | nothing |
| `unreachable` | anything but a refusal (a refused connection, a timeout, a 5xx) | none: the stack's state and the host checks say why |
| `not_set_up` | the bootstrap never finished | a restart (a new one-time password), and the bootstrap again |
| `recovery_leftover` | a recovery value in the vault, or the definition still referencing it | finished first (the end below), then diagnosed again |
| `key_lost` | the key is refused or gone, the sealed administrator signs in | the administrator makes a new key, sealed; once it signs in, the older keys AutoPanel made (described exactly `autopanel core`, or `autopanel core ` and more) are destroyed; others are kept and named. No restart |
| `admin_lost` | neither signs in | the recovery administrator, for one start (below) |

**A lost administrator** is given a new secret by Stalwart's recovery administrator
(`STALWART_RECOVERY_ADMIN`), which the server reads at start:

1. a fresh `name:secret` is sealed as `stack/mail/recovery`, and the stack's definition gains
   `STALWART_RECOVERY_ADMIN: "${sealed:stack/mail/recovery}"`, applied ([sealed
   references](services.md#a-stack-is-a-compose-file-and-the-core-reads-it-itself)): a restart;
2. as the recovery administrator, the core finds the server's one administrator by its role (none,
   or more than one, is refused), gives it a new secret, and seals it;
3. that administrator makes a new key, as for `key_lost` (the recovery administrator cannot: a key
   belongs to an account, and it is none);
4. the definition without the reference is applied: a restart; the recovery administrator must no
   longer sign in, and only then is its value deleted from the vault. Deleted first, a failed apply
   would leave a stack that cannot start.

**One acceptance covers the whole run.** `mail.repair.check` answers the review of the definition
with the reference, and the plan; `mail.repair` runs only with that review's sha256. Step 4 runs on
that acceptance, on success as on failure: a repair never leaves the recovery administrator in
place. Recovery mode (`STALWART_RECOVERY_MODE`) is never used: it stops mail from being served.

**One repair at a time:** it holds the setup lock, so two repairs, or a repair and a bootstrap,
never interleave. While it runs the background sync waits, and the stack's restarts raise no alert.
Each step is on the audit log before it acts, never with a secret. Mail is down for two restarts of a
few seconds each; senders queue and retry.

**Host checks:** `mail-access` (an alert) when the last sync's key was refused; `mail-recovery-active`
(an alert) while a recovery value is left. In the panel: **Mail › Server › Repair access…**

**In the code:** `core/mail/repair.go`, `core/mail/provider/provider.go` (`Repairer`),
`sdk/stalwart/repair.go`, `sdk/stalwart/jmap.go` (`APIKeys`, `DestroyAPIKey`, `SetSecret`),
`core/services/apply.go` (`Apply`, the sealed reference).

## The mail server moves by a reviewed step

**Decided:** AutoPanel pins one version of Stalwart. A new AutoPanel that pins a newer one sets up new
mail with it, and **leaves a host that has mail as it is** until an administrator says **Mail › Server ›
Update…** (`mail.update`). Until then a host check says that the mail server is older.

**Why not by itself:** mail stops for it, at a time nobody would have chosen. **Why not by changing the
image alone:** from v1.2.4 on Stalwart changes its own settings at its first start, and a server that
does not come up would leave data that the one before was never made to read.

| Step, in the store | What happens | If it ends here |
| --- | --- | --- |
| `pulling` | the image is pulled, and a DNS pass that runs is waited for; mail runs | nothing was changed |
| `copying` | the gate closes mail's ports, the server stops, its folder is copied beside it | the server before starts |
| `trying` | the new server runs on the copy, and has to answer | the copy goes, the server before starts |
| `moving` | decided: the copy takes the folder's place, and the new server starts for use | it goes on from here |
| `going back` | the copy goes, and the server before starts on its own data | it goes on from here |

- **The data of the server before is not touched until the move is decided.** So the way back is a
  start, and the old server never opens what the new one has written: there is no moment at which it
  could.
- **The trial has no way out.** It is the stack's own units under another name, on a network Podman
  calls internal: no route leaves it, by name or by address. A message that waits in the queue would
  otherwise go out from the trial, and once more from the server before when the trial fails.
- **And no way in:** the trial publishes none of mail's ports, and its management API at a port of
  its own (18481, root's alone), so neither what the gate still sends nor a change that was admitted
  before the move reaches it. The gate forwards nothing from before the copy to
  the end: its ports are set from the store, under the lock a move closes them under. What a stranger's
  server cannot deliver it keeps and tries again, so nothing is taken in by a server that is then
  thrown away. AutoPanel refuses changes to mail meanwhile (`mail.updating`), and no pass runs.
- **It has to have everything:** AutoPanel's key signs in, and every domain, account, alias and DKIM
  key of the server before is there. Its messages are not read one by one.
- **Nobody else touches the stack.** From before the copy to the end, `services.start`, `stop`,
  `restart`, `pull`, `apply` and the rest refuse it (`services.held`), and so do a repair and mail's
  removal. The store
  says so, and not the process: it holds across a restart of AutoPanel, and a store that cannot be
  read holds it too.
- **A move does not begin in a deploy of the stack.** It writes that it holds the stack under the
  stack's own lock, and only when no deploy is under way; then it closes mail's ports. So a deploy
  comes before, and the move ends with nothing closed, or it is refused. Otherwise mail would be
  closed while the deploy pulls.
- **Each step is in the store before it is taken.** The stack is stopped as a person stops one, so a
  boot does not start it, and the core's next start takes the move up. From `moving` it only goes
  forward; what fails there is tried again every 20 seconds and said by a host check.
- **A cut of power changes nothing of that.** What a step did is on the disks before the next is
  written, and the record is on its disk before the step is taken: SQLite is opened with
  `synchronous(FULL)`, as in WAL mode with `NORMAL` the last commits can be gone afterwards. On a
  PostgreSQL with `synchronous_commit` off each transaction asks for `local`; one with `fsync` off
  can promise nothing, and no move is begun or decided on it.
- **A decision whose answer was lost is read from the store.** The commit may have landed before the
  connection ended. Until the store says which it was, mail stays stopped.
- **It ends with what was accepted.** The record holds the image and the SHA-256 of the definition. An
  AutoPanel of another version that takes the move up writes that definition, and not its own; if it
  would write it differently it changes nothing and says so.
- **After the decision there is no way back,** and the review says so. The folder as it was before is
  kept as `stack.before` in the mail user's home until the next move, for an administrator who
  needs something of it. It takes as much room as mail did.
- **Only a move that was tried** is offered (`moves` in `sdk/stalwart/product.go`): two versions that a
  server with stored mail was taken between. The same major version is a label and no proof.
- **A repair stays on the version the host runs.** It is not a way to a newer one. A definition that
  cannot be read, or names an image AutoPanel never wrote, ends the repair before it writes anything.
- **The disk must have room** for mail's data once more, and some: refused before anything is stopped.
  On a file system that shares blocks (XFS, Btrfs) the copy takes neither time nor room.

**In the code:** `core/mail/update.go`, `core/services/trial.go`, `host/mail/data.go`;
`TestACoreThatStopsInAMoveTakesItUp` stops AutoPanel at each step there is.

## The mail server's memory

**Decided:** the mail server may hold 512 MB, and AutoPanel gives it settings that keep it within that:

| Setting | AutoPanel's | Where |
| --- | --- | --- |
| what the store gathers before it writes | 16 MB | `etc/config.json`, read at a start |
| what the store keeps of what it has read | 32 MB | the same |
| tasks that index new mail at once | 1 | the API, `x:Search` |
| messages in one such task | 10 | the same |
| messages being taken in, together | 64 MB | the API, `x:SystemSettings` |

**Why:** the limit protects the rest of the host, and the server's own settings are for a machine it
has to itself. Up to v0.2.22 it had 250 MB and those settings. **The limit and the settings go
together:** they were measured together, and neither does alone what both do.

**New mail is set up with them.** A host that has mail keeps what it has until an administrator says
**Mail › Server › Update…**, like a move to a newer version, and for the same reason: mail stops for it.
The host check `mail-memory` says that there is more to give.

| Step, in the store | What happens | If AutoPanel stops here |
| --- | --- | --- |
| `waiting` | a DNS pass that runs is waited for; mail runs | nothing was changed |
| `changing` | the gate closes mail's ports, the server stops, its file and its definition are changed, it starts and has to answer once | it is done again from its beginning |
| `setting` | the API's settings are given in whatever moment it answers, and it is started again | it goes on from here |
| `going back` | the file and the definition as they were, and a start | it goes on from here |

- **Nothing is copied:** no message is touched, and the version stays. The file as it was is in the
  record before it is changed.
- **Nothing is asked of the server before it.** One that is ended again and again at its start hardly
  answers, and it is the one that needs the step. For the same reason one answer is enough to go on,
  and the way back waits for none.
- **A server that answered and did not take every setting keeps what it was given** (`settings
  missing`): more memory is better than less. The step is offered again, and `mail-memory-partly` says so.
- **A move to a newer version brings all of it:** the file is changed in the copy, and the API's settings
  are given to the trial. An older server that does not run steadily cannot be asked what it holds,
  which a move begins with: it is given memory first, on its own version, and moved after that.
- **A file of settings that AutoPanel does not know,** such as another store's, is left as it is.
- **New mail is refused on a host with less than 1.75 GiB,** before anything is made. A host whose
  memory cannot be read is not refused. One that has mail already, or a set-up of it half done, goes on:
  it is told what its memory may mean, in the review and before this step.

**In the code:** `core/mail/memory.go`, `sdk/stalwart/tune.go`;
`TestACoreThatStopsWhileMemoryIsGivenGoesOn` stops AutoPanel at each step there is.

## Who is signed in sends under their own address

**Decided:** a message of somebody who is signed in is refused unless it has one `From` header that
names one address, and that is the address it is sent from. Stalwart holds the envelope's sender to the
account's own addresses (`mustMatchSender`) and does not look at `From`, which is what a mail app shows.
A script of its own, which runs once a message is in, compares the two. Until v0.2.24 there was none, and
a mailbox could send under any name.

- **Two addresses, or two headers, are refused,** also when one of them is the sender's: a mail app shows
  whichever it likes. So is a group (`a name: an address;`), whose name may be another's address. The
  header is looked at as it is written: outside a quoted name it has no colon and no semicolon.
  So an honest one with a colon in a comment is refused too.
- **A `Sender` header is held to the same,** for some mail apps show it before `From`.
- **It holds for every way of sending,** a mail app's and the mail page's. Mail from other servers has
  nobody signed in and is not judged by it; nor are copies that the server sends on.
- **An alias is an address of one's own.** A mail app that puts an alias in `From` and the account's
  address in the envelope is refused, and told why: the script cannot know an account's aliases.
- **The name beside an address can say anything.** No rule can know which name is somebody's.
- **New mail is set up with it. Mail that is there already gets it at the next hourly pass,** with no
  stop: the server takes its settings anew while it runs. Each pass looks, so a rule that was changed or
  taken away comes back.
- **A script of the administrator's own at that stage is left,** and the host check `mail-sender-rule`
  says that a mailbox can send under another address unless that script prevents it. `mail-sender` says
  that the rule could not be given. Both are alerts: the host is as open in either case.
- **A rule that was written and not yet taken is known for it:** the script's own description says which,
  so a core that stops in between does it again.

**In the code:** `sdk/stalwart/sender.go`, `holdSender` in `core/mail/sync.go`; `TestSendersAgainstStalwart`.

## Mail's rules name no mail server

**Decided:** mail's business logic (`core/mail`: the verbs, the setup transaction, DNS ownership,
DKIM rotation, the app-password lifecycle, the store and the vault) reaches the mail server only
through two interfaces of its own, in neutral terms (`core/mail/provider`):

- **`Server`** is a running server: domains, the records a domain needs, accounts (each made with
  a password nobody knows, in whatever form the server stores one), app passwords, DKIM keys, certificates. It answers the provider's errors
  (`ErrRefused` with the server's words, `ErrOverLimit`, `ErrUnauthorized`).
- **`Product`** is the server as AutoPanel runs it: its stack definition (with mail's loopback
  ports), its CPU needs, the line of its first start that holds a one-time credential, what to
  mask in its logs, its bootstrap (through an environment that reads the journal, restarts the
  stack and seals values under `mail/`), and its client.

Stalwart is one implementation, `sdk/stalwart`: JMAP, its image and inside ports, `x:Bootstrap`,
the zone file and every quirk recorded above live there and nowhere else. The app's wiring
(`app/core.go`) is the one place that names it. **Moving to another mail server of the same kind
is a new SDK package and no change to `core/mail`.** The kind: a server that runs as one container
stack, is managed over an HTTP API on a loopback port, and gives a first credential at its first
start. A server set up through configuration files, or with no such credential, would need
`Product` widened first. Moving the mailboxes themselves is its own design.

**The contract is a test suite,** `core/mail/provider/conformance`. It runs against the server in
memory (`provider/memory`, on which `core/mail`'s own tests run) and against a real Stalwart on a
throwaway machine (`sdk/stalwart`'s `TestStalwartConforms`, `TestBootstrapAgainstStalwart`). A
new SDK ships when it passes it against its real server. The suite must be given a way to sign in:
without one it fails, for an app password that was never tried proves nothing. The server in
memory is a stand-in for tests, not a second provider: that the rules run on it does not show that
another real server fits.

**The boundary is tested:** `core/mail/boundary_test.go` fails when `core/mail` or
`core/mail/provider` depends on an `sdk/` package, or names a server in an identifier or a string.

**Rules any server is held to, kept in `core/mail`:** an app password's secret of fewer than 128
bits is refused and revoked; an expired app password is never kept (a server may revive it).
That a mailbox's own password is one nobody knows is the provider's to keep, and the suite's to
check: a locked account's app password still signs in, and nothing else of it changes.

