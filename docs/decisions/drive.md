# The drive

Each member has a drive: folders and files, shared with other members by name. This page grows
with the feature. So far the store and the rules exist: folders, shares, quotas, the trash, and
the life of an upload from the moment it is asked for. **No file can be uploaded or downloaded
yet:** nothing here moves a byte, and no bucket is used. The drive is off on a host until an
administrator turns it on (`drive.set`).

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
  is disabled. Nothing in the trash is shared.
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
  still being sent, refused once it is dead.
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
- **A member can purge the old contents of replaced files** without touching the files: one
  file's, a folder's, or the whole drive's. A full drive says how much the trash and the old
  contents hold.

**In the code:** `core/drive/nodes.go` (`Trash`, `Restore`, `Purge`).

## The bounds

**Decided:** everything is bounded, and each bound is refused at its figure, saying the figure.

| Bound | Figure |
| --- | --- |
| A file | 5 GiB |
| A new drive's quota | 5 GiB; an administrator sets a member's |
| Uploads at once | 2 a member, 4 in all; one that is begun and not yet sent counts |
| A ticket | 15 minutes to be claimed |
| An upload's lease | 2 minutes from each renewal |
| An upload, in all | 6 hours |
| A dead content's grace | 1 hour |
| A folder | 10,000 nodes; folders 16 deep |
| A drive | 200,000 nodes, the trash included |
| A list | a page of 200 |
| A node's shares | 64 members |

- **A move is checked with everything the node carries:** a folder is no deeper at its new place
  than folders may be.
- **A quota is never set below what the drive holds and has reserved.**

**In the code:** `core/drive/drive.go` (`Limits`, `DefaultLimits`).

## An administrator's part

**Decided:** an administrator turns the drive on or off, sets a member's quota, sees each drive's
size, and removes a member's drive whole. None of it reads a name or a file. Turning the drive on
or off, setting a quota and removing a drive are in the audit log.

- **These verbs are their own area,** the admin's only, and are served on the admin host, never
  on the application host.
- **Removing a drive makes every content of it dead in that transaction,** so every key is erased
  there and an upload under way is refused at its sender's next word.
- **A member whose drive holds anything is not removed,** and the refusal says so
  (`auth.has_drive`). Once the drive is removed the member can be: the dead rows that are left name
  no one.

**In the code:** `core/drive/list.go` (`SetQuota`, `Usages`, `RemoveDrive`), `core/drive/module.go`,
`app/drive.go`.
