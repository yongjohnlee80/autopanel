# The drive

Each member has a drive: folders and files, shared with other members by name. This page grows
with the feature. So far the store and the rules exist (folders, shares, quotas, the trash, and
the life of an upload from the moment it is asked for), and so do the format a content's bytes
are encrypted in, the storage that keeps them, the process that moves them, and the gate's route to
it. **Nothing sweeps the bucket yet:** what an upload that failed could not remove by itself stays
there. Until that is here the drive is not for use on a host. It is off until an administrator turns
it on.

## The structure is the store's; a file's bytes are never in it

**Decided:** a drive's folders, files, names, shares and quotas are rows in AutoPanel's store. A
file's content will be one encrypted object in a bucket, under a random name. The store holds
nothing of a file's content and no key in the clear.

- **A node is a folder or a file of one member's drive.** It never changes its owner: a move is
  within one drive, and to give someone a file is to share it. The store itself refuses a node
  under another member's folder.
- **A name is unique in its folder among the nodes that are not in the trash,** compared
  case-folded (Unicode's simple folding, a rune at a time). Two names that differ only in how an
  accent is composed are two names. A name is 1 to 255 bytes of UTF-8, with no slash and no
  control character, and is not `.` or `..`.
- **A file has no size of its own:** its size is its content's.
- **A content is one upload:** one key, one object, written once. Its row says which state it is
  in, and the store refuses a row whose columns do not fit its state (a whole content with no
  file or no key, a dead one that still names an owner).
- **A quota is a row a member:** bytes allowed, used and reserved, and how many nodes the drive
  holds. Used plus reserved is never above allowed: the store refuses the row otherwise.

**In the code:** `core/drive/drive.go`, `core/drive/name.go`, `store/drive.go`,
`sql/deployments/*/000013_update_drive.sql`.

## Who may do what

**Decided:** one function decides, for every verb and for every step of an upload. A right is
worked out from where a node is now, at each call, and is stored nowhere on the node.

| | Owner | Shared with, to read | Shared with, to change | Anyone else |
| --- | --- | --- | --- | --- |
| List, read | yes | yes | yes | no: "no such file" |
| Add into, replace, rename, move within | yes | no | yes | no |
| Share, move out, put in the trash, restore, purge | yes | no | no | no |

- **A share of a folder covers what is under it,** now and later. A node moved out of a shared
  folder is no longer shared by it; one moved into it is. A node shared two ways has the wider
  right.
- **A writer changes what is under the folder they were given, never the folder itself:** its
  name and its place belong to the folder it is in, which is the owner's. A writer moves a node
  only within a folder they were given, so never out of it.
- **Only the owner changes who a node is shared with.** A writer cannot share on.
- **What a writer adds to a shared folder is the folder owner's,** and counts against the owner's
  quota. The node keeps who added it, so the owner sees it.
- **A share is with an enabled member.** A disabled member's shares give nothing while the member
  is disabled, and give it again once the member is enabled; its owner can end one meanwhile. Nothing in
  the trash is shared.
- **A refusal for what the caller may not know of is "no such file":** the same error for a node
  that is hidden and for one that is not there.
- **An administrator is a member like any other here.** The role is not in the table, and the
  function is not told it. Every role has a drive; `drive` is its own area in the roles' table,
  open to all of them, because what a caller may do is decided here by owner and share.
- **A token reaches no drive.** A member's verbs are a browser session's, or the console's.
- **Nothing a member's verb was given reaches the audit log.** A verb's contract marks its param
  as personal, and the hosts record none of it: a file's name is its owner's to know. The entries
  the drive itself writes (a share set, a purge, a quota, a drive removed) name a node by its
  number and a member by name.

**In the code:** `core/drive/access.go` (`May`, `MayMove`), `internal/module` (`Personal`),
`host/control/control.go` (`named`), `core/drive/access_test.go` (the table).

## One writer a drive

**Decided:** every transaction that changes a drive first takes that drive's quota row, then
reads what it decides from.

- **The order in which two changes get the row is the order they happened in.** A share removed
  before a commit refuses it; one removed after finds the file there.
- **The row is taken by the transaction's first statement, before anything is read,** on both
  engines. That statement writes the row (making it when the member has none). On PostgreSQL a
  write takes the row's lock: the transaction waits for whoever holds it, and what it reads after
  is what that one committed. On SQLite the store opens every transaction as an immediate one, so
  it is the only writer from its begin.
- **Disabling a member and ending a session take no drive's row.** So a change reads the member
  and the session after it holds the row, as they are committed then. A test makes a commit wait
  for the row on PostgreSQL, disables the member meanwhile, and checks the commit is refused.
- **A read takes no row.** It runs over one moment of the store: a repeatable-read transaction
  on PostgreSQL, so a list never shows a folder as it was and its contents as they are now. A test
  ends a share and moves a hidden file into the folder between a list's two reads: the reader is not
  shown it.
- **The count of uploads at once spans drives,** so a begin also takes one lock of its own for
  the count (an advisory lock on PostgreSQL), after the drive's row and never before it. A test
  holds that lock, and two begins wait for it; one gets the last place.
- **A transaction's first failure ends it.** The store's side of a transaction answers no error
  from a call: after a failure every call does nothing, and the transaction is rolled back with
  that failure whatever the rule went on to decide. A name that is taken is looked for, never
  found out by a statement that fails.

**In the code:** `core/drive/store.go` (`Store.Change`, `Store.View`, `Tx`), `store/drive.go`.

## The life of a content

**Decided:** a content is one upload, and the store holds its state. Every step is one
transaction that moves a content from one named state to another, or is refused. So a step that
is repeated, comes late or races another has one answer, and the bytes it counts move once.

| State | What it is | Counted as |
| --- | --- | --- |
| pending | asked for; its ticket not yet used | reserved |
| sending | claimed by its one sender, whose lease is kept | reserved |
| whole | a file's content | used |
| kept | the content a file had before it was replaced | used |
| dead | nothing may read it; its key is erased; its object is owed a delete | nothing |

| Step | From, to | When it finds another state |
| --- | --- | --- |
| begin | none to pending | |
| claim | pending to sending, once | refused: the ticket is used, over, or another session's |
| renew | sending to sending | refused: the sender stops |
| commit | sending to whole; or to dead when there is no place left for the file | whole or kept, same attempt: the same answer again. Dead: refused |
| abort | sending to dead | dead or gone: done. Whole or kept: refused |
| expire | pending past its ticket's time, sending past its lease or too old, to dead | left alone |
| purge | whole or kept to dead | |
| gone | dead to no row, after its grace | sooner: refused, the row stays. No row: done |

- **A ticket has one sender.** It is good once, in the session that asked for it. Of several
  requests with one ticket, one claims it.
- **A new attempt is a new content,** with a new object name and, when it is sent, a new key.
- **A lease, not an age, says an upload is alive.** The ticket's time is for starting. After the
  claim the sender renews, and an upload of any age that renews is left alone, up to the time an
  upload may take in all. A sender that stops renewing is dead once its lease is over.
- **The lease's time is read by the expiry and by the sender, and by no other step.** A renewal
  or a commit with the right attempt is answered by the content's state: accepted while it is
  still being sent, refused once it is dead. A device's upload is held to more: see "A device's
  way in".
- **A renewal is a sign of life of the session that uploads.** A session ends after 30 minutes
  without a call, and an upload can take hours; without this the commit of a long upload would
  find its session gone.
- **A dead content's row is a marker that stays for a grace,** counted from its death or from its
  lease's end, whichever is later. A write the bucket had already taken can land after its sender
  is dead, so the object is removed again after the grace, and only then does the row go.
- **A dead content names no owner.** It counts against no drive, and its row never keeps a member
  from being removed.
- **Nothing but the drive's own process can name a content being sent:** it is known by its
  number and its attempt, which only its sender was told. A begun upload that is never sent is
  ended by the expiry.

**In the code:** `core/drive/content.go`, `core/drive/content_test.go`.

## A device's way in

**Decided:** a laptop or a phone opens its member's drive by itself, with a secret made for it
alone. Every step of what it does asks the store about the device again.

- **The secret is 32 random bytes,** shown once and kept as a SHA-256. Random bytes need no slow
  hash, so checking one costs a hash and one read by an index. The member's passphrase is never
  a device's secret, and every refusal of a sign-in is the same.
- **A device reaches what its member may, or less:** it can be bound to one folder, to reading,
  and to a time when it ends. Outside its folder nothing is there for it.
- **A content is begun by a session or by a device, exactly one.** The row says which. A
  download is asked for with one of the two as well.
- **A device's upload is refused at its next renewal** once the device is revoked, has ended or
  may not write, or its member is disabled or has a passphrase to change. A session's upload is
  answered by the content's state alone, and the session is read at the commit: a person who
  signs out while a file is on its way finds it refused then. Nobody is at a page for a lost
  laptop, so it is stopped sooner.
- **What a device uploaded stays when it is revoked.** The content names the device by a plain
  number, and a number is never given twice.
- **A device's last use is written once a minute at most:** a client asks for every file it
  shows, and each write would hold the member's drive.

- **Making a device asks for the member's passphrase again** (`drive.device.add`), as every verb
  that makes a credential does. A session left open on a borrowed computer must not become a way in
  that outlives it. Revoking one asks for nothing: ending a lost laptop's way in has to be quick.
- **An administrator sees that a member has devices, and can end one** (`drive.member.devices`,
  `drive.member.device.revoke`), also with the drive off. They see no name and no folder, which are
  the member's own words, and can make none.
- **A member finds their devices in a tab of the drive,** beside the trash, and only while devices have a host:
  `drive.quota`, which the page asks for as it opens, says its name, so the tab costs no request.
- **A new device reads and saves, and works until it is removed,** unless its member says otherwise. What it removes
  or saves over can be brought back; one that could only read would fail at the first save. The list says when
  each was last used.
- **The secret is shown until its member says they are done.** Escape does not put it away, and nothing shows it
  again. Leaving the page, by the browser's back button too, is not stopped, and loses it. After an answer that was lost the list is read again: a device whose secret nobody saw is there to be
  removed.

**In the code:** `core/drive/device.go`, `core/drive/deviceverbs.go`, `apps/src/drive/Devices.svelte` and what it opens,
their tests, migration 000015.

## An administrator and the members' drives

**Decided:** Users › Drives… in the panel lists the members who have used their drive, with what each holds and may
hold, and says how the drive itself stands: on or off, its bucket, what is still to be deleted there, how the last
clean-up went, and whose figures don't add up.

- **No file, folder or device is named,** and none can be: the verbs behind it answer sizes and counts. A member's
  devices are told by when they were added and last used.
- **A quota is a size with its unit** (`50 GiB`). A number alone is refused: it could be bytes or gigabytes. What is left as it
  is shown stays exactly what it was, though it is shown rounded.
- **Removing a drive wants the member's name typed,** for nothing brings it back.
- **The bucket is not set here:** its secret is typed on the host, into a file (`drive.bucket.set`).

**In the code:** `internal/ui/drives.go`, `internal/ui/qml/dialogs/DriveDevicesDialog.qml`, `internal/ui/drives_test.go`.

## The devices' host

**Decided:** devices open the drive on a host name of its own (`sys.app.set`, `dav_host`), off until
it is named. The gate takes the request, the drive's process answers it, and the core says for every
request whose device it is.

- **Why not the application's host:** a browser that was given a name and a secret for a host sends
  them with every request to it, unasked. There they would stand beside the pages' cookie, which no
  such request may use. So the application's host goes on refusing an `Authorization` header, this one
  drops every cookie, and a request with an `Origin` or a `Sec-Fetch-Mode` header is refused here
  before its credentials are looked at: a browser sends one, a device's file manager neither.
- **Without TLS it is refused, not sent on:** the secret is in every request.
- **The gate puts a prefix of its own before every path** (`/.autopanel-dav`), so no path a device
  names is one the process answers for the application's host. The core checks as well which host each
  request was sent to.
- **The gate can't know a bad secret, so the process tells it,** in a header of the answer that goes
  no further. With it the gate holds an address back before anything of its is checked:

| An address (IPv6 by /64) | Figure |
| --- | --- |
| Requests | 6,000 a minute, 1,200 at once in a burst |
| Requests at once | 16; 64 on the host |
| Requests with nothing proven there in 10 minutes | 20 a minute |
| Refused secrets with nothing proven | 5 in a minute, then it waits a minute |

- **Where a device was proven, a bad one beside it is held by the general rate alone.** Behind one
  address the gate can't tell them apart, and the bad one must not shut the good one out. A guesser
  there can slow a home down and not get in: the secret has 256 bits.
- **A core that doesn't answer is no refusal,** and counts against nobody.
- **A device has a rate of its own in the process,** 1,800 a minute and 600 at once in a burst, wherever
  it asks from. Past it a request waits its turn, and is refused only when that is more than ten
  seconds away. The first figure was 600 a minute with a refusal: a program that walks a tree asks
  once a folder and met it after 120, and two of the three that were tried (cadaver, davfs2) took the
  refusal for the end.

- **A refusal of the gate's own is not waited on:** one that its client does not take, or whose
  body never comes, ends in ten seconds with its connection. Such a request has no place yet, so
  nothing else would bound it.
- **A `sys.app.set` that does not name this host leaves it as it is.** The verb's older fields are the
  whole of what is to be, and one left out is empty. A caller from before this host would turn it off
  without knowing. An empty `dav_host` turns it off. All of the hosts' names and sources are kept in
  one transaction, so none is ever on for other addresses than were asked for.

Served are `OPTIONS` (with `DAV: 1`, no locks), `PROPFIND`, `GET`, `HEAD`, `PUT`, `MKCOL`, `DELETE` and `MOVE`,
each only to one that signs in. `COPY` and the locks are answered `405`.

**In the code:** `host/gate/dav.go`, `host/drive/device.go`, `app/driveask.go` (`Device`), their tests.

## The drive by path

**Decided:** a device names a thing by its path, name by name from the device's root. The core walks the
path at every request, in the transaction that answers it. Nothing in a path is a number, and nothing a
device kept from before gives it a right.

| Path | Is |
| --- | --- |
| `/` | two folders, `My files` and `Shared with me`; for a device of one folder, that folder |
| `/My files/...` | the member's own drive |
| `/Shared with me/<owner>/<name>/...` | what another member shared with this one |

- **What is not there, what is in the trash and what the member may not know of are one answer,** `404`,
  by every method. The right is asked of the node the path ends at, never taken from the way to it.
- **Two shared nodes of one owner can have one name,** being in different folders. The one made first
  keeps it, and the others are numbered as a taken name is (`report (2).pdf`), past any name that is
  there, and cut to the length a name may have. When the first share ends, the next one has the plain name.
- **A name is found as it was sent, and only when there is none, with its accents composed:** a Mac sends
  them apart, and two names that differ in that alone are two names. Case
  counts for nothing, as in the page.
- **A folder is listed one level deep.** `Depth: infinity`, which is also what no `Depth` means, is refused by
  the RFC's own name for it. The core is asked a page at a time, and each page is written as it comes. A
  list that breaks half way is cut, so that no client takes it for whole.
- **The quota's figures are said in the member's own drive alone,** and only when they are asked for by name.
- **A download is the page's in every other way:** the core is asked again every 30 seconds, with the
  device's own credentials, so a revoked device loses a file half way.

**In the code:** `core/drive/path.go`, `host/drive/propfind.go`, `host/drive/device.go`, their tests.

## Changes by path

**Decided:** a device makes a folder, puts something in the trash and moves or renames it by path, under the
page's own rules. The path, the conditions and the change are one question to the core and one transaction
there: what is changed is what the path leads to then, and a refusal leaves everything as it was.

- **`DELETE` is the trash,** and its owner's alone, as in the page. A folder shared for writing gives no
  right to delete what is in it.
- **A `MOVE` over a file puts that file in the trash,** in the same transaction, so only its owner can do it.
  One over a folder is refused, whatever `Overwrite` says: a folder is never thrown away by a move.
- **Nothing leaves its owner's drive** (`502`), and the folders a device's root shows that are no folders of a
  drive (`My files`, `Shared with me`, a member's name) are nobody's to change (`403`).
- **A condition is about the path it names.** `If-Match` and `If-None-Match` are the request's own path's. An `If`
  header's list is that of the path before it: the request's, the destination, or another. A path that leads
  nowhere, or to another host, is as one where nothing is.
- **`If-Unmodified-Since` is compared with when the thing was last changed,** in the same transaction, when no
  `If-Match` is there. What is gone does not hold it.
- **A `DELETE` with `Depth: 0` does not trash a folder** (`412`): it is not about what is in it.
- **A condition that can't be read, or has nothing in it, is refused,** never passed over: a client that asked for one must not get a
  change made without it. No lock is ever held, so a list with a lock's token does not hold.
- **A folder has no mark of its own.** Only "it is there" and "it is not there" can be asked of one.
- **A new name is kept with its accents composed,** as the page and most clients write it.

**In the code:** `core/drive/pathchange.go`, `host/drive/change.go`, `app/driveask.go` (`Change`), their tests.

## A file sent to a path

**Decided:** a device's `PUT` is an upload like the page's, from the lease and the parts to the commit. It has no
ticket, since the request that asks is the one that sends. The path is walked at the begin and again at the commit.

- **The file goes to the path or nowhere.** It never follows one that was moved and never takes another name: the
  client goes on asking for the path it named. A folder that was moved, or is another one by the commit, refuses the
  upload (`409`), and nothing is left of it.
- **Without a condition the last save wins,** and what it replaced is kept for the trash's days, for the owner to
  bring back. With `If-Match` or `If` the save is refused (`412`) when the file is another one by the commit, too.
- **A size that was not said is asked for as it comes.** Room for 64 MiB is reserved past what came, or as much as there
  is; when the quota or the largest file ends it, `507` or `413`, and all of it is given back. A Mac says the size in
  `X-Expected-Entity-Length`, which is taken for it.
- **The format of the bytes is the same.** A chunk says only whether it is the last one, which a byte read ahead
  tells, and the size is bound into the wrapped key, which is made at the end.
- **An empty file is a file.** Replaced within a minute by the same device it is not kept as something the file
  held: some clients put one first and the real one after.
- **A third upload at once waits for its place,** a minute at most. Some clients take a refusal for the end.
- **The sender says the path and the conditions again at the commit.** The store keeps the folder and the name of
  the begin, and another is refused. The right is the device's own at that moment, so what the sender says gives it
  nothing.

**A client's litter is taken and thrown away:** `.DS_Store`, `._*`, `.Spotlight-V100`, `.Trashes`, `.fseventsd`,
`Thumbs.db`, `desktop.ini`, `~$*`. A `PUT` of such a file is answered as done, for some clients fail the whole save
otherwise. None is there afterwards, and a listing leaves out one that the page put in a folder.

- **Three are folders a Mac makes for itself** (`.Spotlight-V100`, `.Trashes`, `.fseventsd`), and all that is sent into one is
  litter too. **The others are files.** A folder of such a name, which the page can make, is a folder like any other: it is
  listed, and what is sent into it is kept. A device can't make one (`403`), since it would seem to be saved and not be.

**In the code:** `core/drive/pathput.go`, `core/drive/format` (`NewOpen`), `host/drive/put.go`, `app/driveask.go`
(`Put`, `Grow`, `Commit`), their tests.

## What the commit does

**Decided:** an upload can take hours, so the commit takes nothing from the begin on trust.
Holding the drive, it reads again the member, the session, the target as it is now and the right,
and works out where the file goes.

| Since the begin | The commit |
| --- | --- |
| Begun as a replacement; the file is still there, renamed or moved or neither | the content becomes that file's, where the file is now, if the member may still write there |
| Begun as a replacement; the file is in the trash or purged | a new file, in the folder and under the name asked for |
| A new file; its name is free | the file is made |
| A new file; its name was taken meanwhile | the file is made under the next free name (below) |
| The folder was moved | the file is made in it, where the folder is now |
| The folder is in the trash or purged; the member is disabled, signed out, or may no longer write there; no name is free; the folder or the drive is full | refused: the content is dead and its reservation is given back |

- **The file's row is written last.** Until the commit there is no file.
- **A replaced file keeps its old content until the new one is whole.** A failed upload over a
  file changes nothing. The old content is then kept, and still counted, until it is purged.
- **A commit said again gives the same answer and changes nothing,** while its content is whole
  and after a newer upload replaced it: the upload did succeed. The answer is kept with the content,
  so it is the name the file had then: a sender whose right was taken away since learns no later
  one. Once that content is dead the commit is refused.
- **Each row is tested in both orders:** the change before the commit, and after it.

**In the code:** `core/drive/content.go` (`Commit`, `target`), `core/drive/commit_test.go`.

## A name that was taken

**Decided:** a new file whose name was taken while it was uploading is kept under the next free
name: `report (2).pdf`, then `(3)`, up to `(9)`. An upload that is whole is thrown away only when
there is no place left for it; a name costs the member a rename, never a second transfer.

- **Nothing is replaced that the member did not ask to replace.**
- **"Taken" is as names are unique:** compared case-folded, among the folder's nodes that are not
  in the trash, folders included.
- **The number goes before the last extension** (`report (2).pdf`, `archive.tar (2).gz`), and at
  the end of a name with no extension or with nothing before its one dot (`notes (2)`,
  `.bashrc (2)`). A numbered name longer than 255 bytes is not tried.
- **It tells the caller nothing they could not list:** whoever may write in a folder may list it.

**In the code:** `core/drive/name.go` (`Numbered`, `FreeName`).

## The trash

**Decided:** removing is putting in the trash. A node in the trash is restored whole, into the
folder it was in, or purged.

- **What is in the trash still counts against the quota,** and gives its name back to the folder.
  A folder goes with what is under it, and nothing is added to it, renamed or moved in it
  meanwhile.
- **A restore puts a node back where it was.** It is refused while that folder is itself in the
  trash, and when the name was taken meanwhile.
- **Purging makes a content dead, in the transaction that purges:** its key is erased there and
  its bytes are given back there. Its object is removed from the bucket after.
- **What is put in the trash is purged by itself after 30 days,** and so is the old content of a
  replaced file, 30 days after it was replaced. The core does it once an hour and at its start,
  whether the drive is on or off, together with the uploads whose time is over. Each is a transaction
  of its own that reads again what it ends, so a node restored meanwhile stays. The 30 days are in the
  code; there is no setting for them yet.
- **A member can purge the old contents of replaced files** without touching the files: one
  file's, a folder's, or the whole drive's. A full drive says how much the trash and the old
  contents hold.

**In the code:** `core/drive/nodes.go` (`Trash`, `Restore`, `Purge`), `core/drive/tidy.go`,
`app/drivetidy.go`.

## Earlier versions

**Decided:** a file's owner can bring back what the file held before it was replaced
(`drive.node.previous.list`, `drive.node.previous.restore`).

- **They are the owner's alone,** also in a folder shared for writing. A share gives a member what a file
  holds from now on. What it held before the share, or between two saves, was never shown to them.
- **Bringing one back swaps the two.** The content the file has is kept from now on, first, since a file
  has one whole content; then the other is the file's. So it is undone the same way, and its 30 days
  are counted from the swap. Who uploaded each, and when, stays as it was. What the drive uses is the
  same sum, and no byte moves in the bucket.
- **One whose 30 days are over is not there any more,** also when the pass has not come to it yet.
- **A file keeps a hundred at most.** At the save that is one too many the oldest is dead, in the same
  transaction and with no entry in the audit log. A client that saves every few seconds, or saves empty
  files, would otherwise fill the table without touching the quota, and the log with what no member did.

**In the code:** `core/drive/previous.go`, `core/drive/previous_test.go`.

## What became of an upload

**Decided:** the member who began an upload asks the core what became of it, by its ticket
(`drive.upload.get`). An answer can be lost on its way, and a list of the folder would prove nothing:
the file can have taken another name, or been renamed, replaced or removed since.

- **The answer comes from the upload's own row,** which keeps the hash of its ticket and who began it for
  as long as it is there: `waiting`, `sending`, `kept` or `not_kept`. The last two are for good.
- **A ticket whose time or whose session is over is `not_kept`:** a claim is refused by the same looks,
  and neither comes back. A sender whose lease is over is ended by the question, as the pass would
  end it, so that a commit that comes later is refused.
- **`drive.upload.cancel` ends an upload that no sender has claimed.** A member who stops one may have its
  last bytes on their way still: only the core can say that they will not be taken. The place and the
  room it held are free at once, and not after its ticket's 15 minutes.
- **No row is "no such file", never "not kept".** A row goes a while after its content is dead.
- **Of the file it tells only what the member may read now.** That their upload was kept is theirs to
  know; its name, its place and whether it is in the trash are not, once a share is gone.
- **`number: true` in `drive.upload.begin` takes the next free name** when the one asked for is taken, by
  the rule a commit has for a name taken meanwhile.

**In the code:** `core/drive/outcome.go`, `core/drive/outcome_test.go`.

## The sweep

**Decided:** the drive's process removes from the bucket what the core says is dead, once an hour and
at its start. Nothing is removed on any other word: no answer from the core, or a failure of the
bucket, leaves a thing as it is for the next sweep.

- **First the unfinished uploads, then the objects.** A finish that comes after its upload was
  aborted makes no object. The core ends the uploads whose time is over before it answers a sweep's
  first question, so a sender that is gone holds up nothing.
- **An unfinished upload is aborted when no content being sent has its name.** The bucket's list is
  read before the core is asked, so an upload begun meanwhile is not on it.
- **A dead content's object is deleted at every sweep until its row goes,** also when it was deleted
  before: a write the bucket had taken can land after the first delete.
- **The row goes when three things are so:** its grace is over, the bucket's whole list of unfinished
  uploads, begun after that, has none of its name, and the bucket itself answers that it has no such object. A sweep that
  aborted an upload of that name leaves the row for the next one.
- **One that fails holds up no other.** The sweep goes on, says how many failed and the first reason,
  and is tried again after a minute, then two, and so on up to the hour. A sweep takes half an hour at
  most, and the next goes on where it stopped.
- **The bucket keeps no old versions.** One that does hides a removed object and still holds, and
  bills, its bytes, while it answers that there is no such object. It says so in its answer to the
  delete, so each delete is checked: the try refuses such a bucket, and a sweep that meets one stops
  there, writes why in the log and lets no row go, also when versions were turned on after the bucket
  was set. Turning them off again is not enough: such a bucket still hides what it removes. A bucket
  that keeps old bytes in another way and does not say so is not noticed.
  The way out of one that was set already is to give it up (`drive.bucket.leave`).
- **What is not the drive's is left alone.** A content's object is 52 random letters and digits, the
  last an `a` or a `q`, and
  the sweep aborts uploads of that form only. It also aborts one that a try of the bucket left behind,
  once it is an hour old by the bucket's clock; with no time, or one that can't be, it stays and the
  log says so.
- **One panel, one bucket.** A panel aborts another's uploads as nobody's. The case to watch for is a
  host moved to a new machine while the old one still runs on a copy of the store: the old one aborts
  the new one's uploads, and after 30 days empties a trash the new one may have restored from. So
  turn the old host's drive off, or change the bucket's key, before the new host starts.
- **Once a day, at its start, and at once under new settings, every object is listed.** Objects no content has are counted in the
  log, up to ten of them by name, and never deleted: the row that would say why they are there is what
  is missing.
- **With the drive off, the process runs for as long as anything is dead.** The core answers a sweep's
  questions, and refuses every claim, renewal, commit and read. When the last dead row is gone the
  core stops the process. It looks again after each of its own hourly passes, which can leave a
  content dead with the drive off. Without this another bucket could never be set, since that needs
  the drive off and no content left.

### What the sweep found

**Decided:** the process tells the core what each sweep found, and the core holds it in memory, for
the bucket it is about. No table: after a start, and for another bucket, it says that nothing was
looked at yet, which is not "nothing found".

- **Setting another bucket drops it all,** in the same step, so setting the first one again finds
  nothing of before. A word from a sweep with older settings is refused.
- **Three times are kept apart:** the last sweep, the last that did all of it, and the last whole list
  of the bucket's objects. A list that failed or was cut short replaces nothing, and one the core did
  not take is made again by the next sweep, not a day later.
- **A failure is one word** (`keeps_old`, `bucket`, `core`, `time`). The bucket's own words are another
  host's: they are in the drive's log alone. That the bucket keeps old versions is said whatever else
  failed before it.
- **`drive.sweep.get` answers it to an administrator,** with how many deletes are owed, how many of
  those have waited for a day, and ten names at most of objects no content has.
- **System › Host checks says what is wrong:** `drive-keeps-old`, an alert: nothing removed goes, and
  the sweep has stopped. `drive-late`, an alert: contents dead for a day that are still owed a delete;
  not said beside the first, which is why. `drive-unknown`, a notice: objects no content has.
  `drive-figures`, an alert: how many drives' figures are not the sum of their contents. It names no
  member, since a viewer's token reads Host checks; `drive.sweep.get` does, to an administrator. The second
  and the last are read from the rows, so they hold after a start too.

**In the code:** `core/drive/found.go`, `app/drivechecks.go`, `host/drive/sweep.go`, `core/drive/tidy.go` (`Owed`, `Unsent`, `Unknown`, `Owing`),
`app/driveask.go` (`driveWanted`), `app/drivesweep_test.go`, `app/drivegarage_test.go`.

## How a content is encrypted

**Decided:** a content's bytes are encrypted on the host, before they go anywhere, under a key of
the content's own, in chunks that each carry their place. A bucket can hand back nothing but the
bytes that were written, in their order and to their end, without the read failing. The format is
fixed: what format 1 wrote, every later version reads.

```
content key  K  = 32 random bytes, a new one for every content
wrapped key     = nonce | AES-256-GCM(drive key, nonce = 12 random bytes,
                    aad = "autopanel-drive-key" | uint32(format) | uint64(content) | uint64(size) | uint32(C)) over K
chunk i         = AES-256-GCM(K, nonce = uint32(0) | uint64(i),
                    aad = "APD" | uint8(format) | uint64(content) | uint64(i) | uint8(last: 1 or 0)) over plaintext[i*C : (i+1)*C]
object          = chunk 0 | chunk 1 | ... each C+16 bytes but the last
C               = 4 MiB for a new content; a content's row says its own, never more
n (chunks)      = 1 when size is 0, else ceil(size / C)
object's bytes  = size + 16*n
```

Every integer is big-endian and of the width written. `content` is the content's number in the
store.

- **A key seals one content, each chunk once,** so a chunk's number is a safe nonce. The writer
  goes forward only and seals nothing after a failure. A part the bucket did not take is sent
  again as the same bytes; nothing is sealed twice under one key and number.
- **A chunk carries its place:** which content, which chunk, and whether it is the last. A chunk
  of another content, one out of its order, one repeated, or an object whose last chunk is gone
  fails the read.
- **The reader knows what to expect before it reads.** A content's size and chunk size are in its
  row and bound into its wrapped key, so a row whose figures were changed opens nothing. An object
  of another length than the content's is refused before a byte of it is read.
- **No byte of a chunk is given out before the whole chunk passed its check.**
- **A range is found by arithmetic:** the chunks that cover it, asked of the bucket once, and no
  other byte. A ranged read shows that those chunks are right. It says nothing of the others.
- **The edges are fixed.** An empty file is one chunk of no bytes, a 16-byte object, and it is
  checked like any other. A file of exactly k chunks has k, with no empty one after.
- **A part of an upload is two chunks,** so every part but the last is of one size, above the
  5 MiB a bucket asks, and a chunk never lies across two parts. The plaintext is read into the part and sealed where
  it lies, so an upload holds one part and no more.
- **A body is exactly the size the content was begun with.** One that ends sooner or goes on is
  refused, and the last part is never given for one that goes on.
- **Only what the object holds makes it damaged.** A bucket that failed or a connection that broke
  is its own error and says nothing of the object.
- **The size is not hidden.** The object's length gives the file's size to the byte.
- **The drive's key has generations.** A content's row says which one wrapped its key, and that
  one opens it after a newer one exists.
- **The standard library alone** does the encrypting.
- **The tests hold an object that a second implementation wrote,** from the description above and
  sharing no code with this one. It reads here, and the same key and bytes write the same object
  here, byte for byte: the format cannot change unnoticed.

**In the code:** `core/drive/format/format.go`, `core/drive/format/format_test.go`.

## Where contents are kept

**Decided:** contents are kept in an S3-compatible bucket, behind one interface that knows objects
and their bytes and nothing else: no name, no folder, no member, no key. The drive's rules name no
bucket, and one package speaks the protocol.

| Verb | What the bucket is asked |
| --- | --- |
| put | write an object whole, in one call: a content of one part |
| begin, part, finish, abort | write an object in parts, one after another from 1 |
| read | the bytes of a range, and the object's whole length, in one answer |
| length | how long the object is |
| remove | delete the object; done also when there was none |
| unfinished | list the uploads begun and neither finished nor aborted, a page at a time |
| abort by name | end an upload from that list; done also when it is already gone |
| objects | list every object, a page at a time |

- **Every verb asks the bucket one thing, and none decides anything.** What is alive, what is
  removed and when are the core's to say. The storage lists what the bucket holds and does what
  it is told.
- **The storage holds no bytes of its own.** A content of one part is put whole and a larger one
  is sent in parts, by two verbs, so the one part an upload holds is its sender's and nothing is
  kept twice.
- **Any failure of a part means it was not taken,** however the failure came: the bucket's own
  refusal, or a connection that closed while the part was sent. The same bytes are sent again.
- **A finish's answer is not the last word.** A bucket can answer a finish as done with an error
  inside, and an answer can be lost after the bucket carried the finish out. A finish says done
  only when the bucket did; after any other answer the object's length settles it.
- **"No object" is the bucket's own answer and nothing else.** A bucket that cannot be reached,
  that is not there, or that failed is an error, never "no object" and never "done": a caller
  that heard either would forget objects the bucket still keeps. The length of an object asks
  twice before it says there is none, because the first answer carries no body and a bucket that
  is not there gives the same one.
- **Lists go on from the bucket's own place,** given back as it came. A page of unfinished
  uploads can end among one object's uploads, and each upload is still listed once.
- **Everything is given explicitly:** the endpoint, the region, the bucket, the key, and how the
  bucket is addressed. Nothing is read from the environment, from a shared configuration file or
  from a proxy setting. A request carries a checksum only where the protocol requires one, a call
  is tried twice at most, and a call's time is its caller's to set.
- **A connection a transfer,** over HTTP/1.1: what a transfer holds is its part and the socket's
  buffers, and a slow transfer does not hold up another.
- **The protocol is spoken by the AWS SDK for Go v2,** in `sdk/s3` and nowhere else: a test fails
  when any other package imports it, or when the rules come to depend on it. A maintained client
  signs the requests and reads the answers; the drive adds no code of its own for either.
- **One suite says what a storage must do,** and every storage passes it: the one in memory, which
  the drive's own tests run on; the S3 one against a bucket of the test's own, which behaves as
  Garage v2.6.0 did on a test host; and the S3 one against a real bucket, when one is given.
  The suite includes a finish answered as done with an error inside, a finish whose answer is
  lost, a part cut off while it is sent, a bucket out of reach and a bucket that is not there.
- **A bucket is used for the drive when the suite passes against it.** It passes against Garage
  v2.6.0. It has been run against no other bucket yet.

**In the code:** `core/drive/storage/storage.go`, `core/drive/storage/memory/memory.go`,
`core/drive/storage/conformance/conformance.go`, `sdk/s3/s3.go`, `core/drive/boundary_test.go`.

## The bucket and the drive's key

**Decided:** where the contents are kept, the bucket's secret and the drive's own key are sealed in
the vault. The core keeps them and gives them to the drive's process; the core reaches no bucket.

- **`drive.bucket.set` keeps a bucket only after it was tried:** one small object written,
  measured, read and removed there, under a name no content can have. A try that fails leaves what
  was set before. A bucket that keeps old versions of its objects fails it, and keeps the 64 bytes
  the try wrote.
- **The drive can't be turned on with no bucket.**
- **The endpoint is `https`.** Contents are encrypted either way, but a request that is read on its
  way could be sent again. `http` is taken only for a literal loopback address (`127.0.0.1`,
  `[::1]`), where a tunnel to another machine ends. A name is refused there, `localhost` too: a name
  can come to mean another host. Nothing allows it anyway.
- **While any content has a row, in any state, only the bucket's key changes.** The contents are in
  the bucket that is set, an upload under way has parts there, and a dead one is still owed a
  delete there. Another endpoint, region, bucket or way of addressing it needs the drive off and no
  content left. The look for contents is made again after the new bucket was tried, and from
  that look until the new bucket is kept no upload can begin and the drive can't be turned on: both
  wait. The drive is turned off only once an upload being asked for has its row.
- **A bucket that can't be reached any more can be given up on** (`drive.bucket.leave`), or no other
  could ever be set. A new key for it comes first: that often is all it needs. An administrator names
  the bucket whole (endpoint, region, name and way of addressing it) and how many deletes it is owed,
  as `drive.bucket.get` tells them, on the host. The drive is off and no content is left but dead
  ones, or the process is not touched. Then it is stopped, and nothing starts it until the rows are
  gone: what the core had already read would otherwise start it again behind the stop. All is
  compared again, and the rows go in one transaction with the audit log's entry. It says nothing of the bucket: the
  objects, old versions of them and unfinished uploads stay there, may be billed, and nothing removes
  them later.
- **The drive's key is made once, at the first set, and no set replaces it.** It is kept before the
  settings that name it.
- **The settings have a generation,** which rises at every set. The core says it with every claim,
  read and renewal, so the process asks for a new key before the old one is refused.
- **No verb shows the secret or the drive's key,** and the audit log holds neither.
  `drive.bucket.set` is not a browser session's: the secret is given on the host, on
  stdin (`autopanel --call drive.bucket.set -`), so that no command line holds it.

**In the code:** `core/drive/bucket.go`, `core/drive/bucket_test.go`, `app/drive.go` (`driveVault`).

## The drive's process

**Decided:** the process that moves the bytes (`autopanel --drive`) decides no right and no
content's fate. It asks the core on a socket only it reaches, and does what it is told. The core
never sees a file's bytes. The core starts it while the drive is on, or while it is off and the
bucket is owed a delete, and stops it after; a start or a stop the host did not take is asked for
again until it is done, always of the latest setting.

- **It asks, and the core answers:** the settings, a claim, a renewal, a commit, an abort, a read,
  and the sweep's. One question and one answer a connection, each one bounded line. At most 16 are
  answered at once.
- **The socket is one user's,** the process's own: the kernel says who is at the other end, and any
  other user is refused. It reaches no verb.
- **It passes a browser's request as it came,** and parses no session. The core checks
  that it was sent to the application host by the method that step has, and finds the member by the
  browser login's own checks: for an upload the session, the page's own origin and its second
  token, as for every change; for a download, which is a link a browser follows, the session.
- **A download is asked again while it runs,** naming the content that is being sent. It is refused
  once the share, the member, the session or that content is gone.
- **No answer is never a yes, and it is not a no either.** A core that does not answer is told
  apart from every refusal, because a commit that got no answer may have been made: it is said again
  with the same attempt.
- **With the drive off, the vault locked or no bucket set, nothing is claimed or read,** and a
  ticket is not spent. An upload can still be given up, which frees what it had reserved.

- **It holds the drive's key and the bucket's credentials in memory** and writes them nowhere. Until
  it has them it answers `503`. A transfer keeps the credentials it began with to its end, so an old
  key of the bucket is best revoked once no transfer runs on it.
- **It reaches its bucket and nothing else.** A request to another scheme, host or port is refused
  before it is dialled. A name is looked up once a connection, and the address that was checked is
  the one dialled: never this host's own, unless the endpoint is itself a loopback address, and
  never a link-local one or a cloud's metadata service. No redirect is followed. This holds a
  mistake and a hostile answer; it does not hold a process that was taken over, whose unit can't
  name the bucket.
- **Its unit** (`deploy/autopanel-drive.service`) gives it a user of its own, no capability, nothing
  of the core's files, no core dump, and a bound on its memory. Its socket is the gate's group's.
- **Its bound of 192 MiB held with every place taken.** In a trial on an installed build, 4 uploads
  and 8 downloads of 256 MiB were under way together for a minute. The bucket cut 24 parts in the
  middle, each of which was sent again and taken, and held 12 more for 15 seconds; the browsers read
  slowly, and two read nothing for 30 seconds. The highest memory seen was 161 MiB. The kernel never
  held the process back, and all 4 uploads and 8 downloads were whole. Idle, it used 26 MiB.
- **Encrypting is not the limit on arm64 either:** one core of CI's arm64 runner seals and opens about
  3.1 GB a second, some 25 times what a line of 1 Gbit/s carries.

**In the code:** `host/drive/ask.go`, `host/drive/server.go`, `host/drive/reach.go`,
`host/drive/try.go`, `app/driveask.go`, `app/driveunit.go`, `core/drive/read.go`.

## An upload's bytes

**Decided:** an upload is a `PUT` of its ticket. One sender claims it, reads the body a part at a
time, seals it and sends it, and keeps the content's lease while something moves.

- **The gate passes `/v1/drive/` on the application's host to the process's socket,** which the core
  names. It looks at the address, at the kind of the credential and at the rate, as for the API, and
  reads nothing of the body. A transfer takes one of the gate's 96 places and holds no more there
  than any other request, whatever the file's size ([The gate's limits](limits.md)).
- **The lease is renewed every 30 seconds** while a byte came or a call to the bucket is out, and
  each call has a time of its own: 5 minutes for a part, 10 for a finish, 30 seconds for a length.
  A sender takes its lease to be over 10 seconds early, counted from when it sent the renewal, and
  begins no call after that; the lease is looked at again as each request leaves, a second try of the
  client's among them. A core that does not answer extends nothing.
- **Nothing is renewed beside a commit.** A renewal that comes to the core just after the commit finds
  the content whole and is refused, which would end the upload while the commit's own answer is on its
  way: a file that was kept would be said to be in doubt. One that is out is waited for first. When
  the core refuses that one, the upload has ended, and no commit is asked for.
- **The bucket is told to make an object only after a renewal the core accepted.** A sender the core
  has ended, or that can't learn whether it has, makes none.
- **The body is exactly the size that was asked for.** A shorter or a longer one makes no file.
- **Once the whole body is read, the rest does not hang on the browser:** the last part, the finish,
  the object's length and the commit. The gate ends a request in which nothing moves for 5 minutes, and a large
  finish may take longer. A browser that is still there gets the file's number; one that is gone
  finds the file in its list. Before the last byte, a browser that goes ends the upload.
- **The object's length settles every write,** whatever the bucket answered.
- **A commit that got no answer is said again** with the same attempt, until the lease is over. Then
  the browser is told that the file may be there, and nothing is removed on a guess.
- **An upload that fails removes its parts,** and gives back what it reserved. It removes its object
  only once the core has said that the content is dead: with no answer it may be a file's.
- **At once:** 2 uploads a member and 4 in all; a place is held until the last word is said.

**In the code:** `host/drive/upload.go`, `app/driveproc_test.go`.

## A download

**Decided:** a download is a `GET` of a file's number, whole or one range. The file is sent to be
saved and is never shown: a member can upload any bytes and share them, and this is the address
members sign in at.

- **Every answer that carries a file's bytes** says `Content-Disposition: attachment`,
  `application/octet-stream`, `nosniff`, a policy that runs nothing and frames nothing (`sandbox`),
  `same-origin`, `no-store` and `no-referrer`. The name is in `filename*`, percent-encoded, and in a
  plain form in which every byte that could end the header or name a path is `_`.
- **The core is asked again every 30 seconds.** A right that ended, a content that was replaced, a
  drive turned off and a core that does not answer each end the download.
- **Before the first byte a failure is a status. After it the response is cut short,** so the browser
  sees a transfer that broke and never a file that ends early and looks whole.
- **A damaged chunk is never sent,** and is recorded by the content's number.
- **A content has a mark (`ETag`).** A browser that goes on with a download names it, and gets the
  file whole when it was replaced meanwhile, never one content's end on another's beginning.
- **One that stands still is ended:** a minute in which the bucket gave nothing, or the browser took
  nothing.
- **At once:** 4 downloads a member and 8 in all.

**In the code:** `host/drive/download.go`, `app/driveproc_test.go`.

## The bounds

**Decided:** everything is bounded, and each bound is refused at its figure, saying the figure.

| Bound | Figure |
| --- | --- |
| A file | 5 GiB |
| A new drive's quota | 5 GiB; an administrator sets a member's |
| Uploads at once | 2 a member, 4 in all; one that is begun and not yet sent counts |
| Downloads at once | 4 a member, 8 in all |
| A ticket | 15 minutes to be claimed |
| An upload's lease | 2 minutes from each renewal |
| An upload, in all | 6 hours |
| A dead content's grace | 1 hour |
| A folder | 10,000 nodes; folders 16 deep |
| A drive | 200,000 nodes, the trash included |
| A list | a page of 200 |
| A node's shares | 64 members |
| A member's devices | 20 |
| A `PROPFIND`'s XML | 64 KiB, 16 levels, 64 properties of 256 bytes, no `DOCTYPE` |
| Its answer | 8 MiB |
| A path's names | 20 |

- **A move is checked with everything the node carries:** a folder is no deeper at its new place
  than folders may be.
- **A quota is never set below what the drive holds and has reserved.**

**In the code:** `core/drive/drive.go` (`Limits`, `DefaultLimits`).

## An administrator's part

**Decided:** an administrator sets the bucket, turns the drive on or off, sets a member's quota, sees each drive's
size, and removes a member's drive whole. None of it reads a name or a file. Setting the bucket, turning the drive on
or off, setting a quota and removing a drive are in the audit log.

- **These verbs are their own area,** the admin's only, and are served on the admin host, never
  on the application host. The one that takes the bucket's secret is the host's console's alone.
- **Removing a drive makes every content of it dead in that transaction,** so every key is erased
  there and an upload under way is refused at its sender's next word.
- **A member whose drive holds anything is not removed,** and the refusal says so
  (`auth.has_drive`). Once the drive is removed the member can be: the dead rows that are left name
  no one.

**In the code:** `core/drive/list.go` (`SetQuota`, `Usages`, `RemoveDrive`), `core/drive/module.go`,
`app/drive.go`.
