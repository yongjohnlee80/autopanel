# Backups

A copy of each stack and of AutoPanel itself, off the host. Made with [restic](https://restic.net), into
one repository.

## What is promised

- **A service that ran before a backup runs after it,** however the backup ended, and after a restart of the
  core or the host in the middle of one.
- **A run that did not copy everything is never shown as a whole one.**
- **Not promised: a moment.** Stacks are copied one after another. The mail stack's copy and AutoPanel's own
  store are of the same moment; the others are minutes apart.
- **Not promised: a copy safe from whoever has root on the host.** The host must be able to remove old
  copies. A bucket that keeps removed versions protects against that.
- **Not copied:** the drive's files, which are in their own bucket; images, which are pulled again by their
  digest; the keyfile.

## Each stack is stopped for its copy

**Decided:** two copies. The first is made while the stack runs, and is thrown away; then the stack is
stopped and copied again, which sends only what changed since. So it is down for as long as it takes to
read the files that changed.

- **Why it is stopped at all:** a database's files copied while it writes may not open again.
- **What ran is written down before the stop** (`backup_part.ran`), and is what was applied less what a person
  stopped, not what is up at that moment: a service that waits to be started again would else stay down.
  The core's next start brings up what its row names, whatever the run had come to.
- **The stop is not remembered as a person's is:** a restart of the host brings the stack up.
- **The copy's end and the services' are two things.** What was up before the stop is waited for; what had ended
  by itself, or was broken before, is started and not waited for. A service that does not come back is said by a
  host check, and makes no whole copy a failed one.
- **A start of the core has every stack started before it waits for one,** the last run's first: one that does not
  come up keeps no other down.
- **When the first copy does not get through, the stack is not stopped for a second,** and when it is the place
  that does not answer, the run ends there.
- **A named volume that was made and is not there fails the copy:** the disk it is on may be away. One that no
  service has used yet is left out, and the sheet and the run say so. After a restart of the host systemd has
  nothing as made, and the two look the same: a host check says when a copy lacks a volume that an earlier
  one had.
- **After 30 minutes a stopped copy is given up** and the stack started. That night has no copy of it, and
  the run says so.
- **An apply or a deploy that is running is waited for,** ten minutes; then the stack is skipped, and the run
  says so. While a stack is copied, an apply waits.
- **A live copy is marked and can never be put back.** It may lack files that went while it was read. A kept
  copy that lacks one is removed again, and is a failure.

## A run makes a generation

**Decided:** each run has an id. AutoPanel's own copy is the last of it, and holds a sheet (`host.json`) that
names each stack's copy of this run; where one failed, the newest before it, marked as older. That is what
is put back together on another host. A run of one stack makes a copy of it and no generation.

- **AutoPanel's own copy:** its store, by the store's own means while it is in use (`VACUUM INTO`, or a dump
  of PostgreSQL), copied while the mail stack is stopped; its settings' file; the stacks' definitions.
- **The keyfile is in no copy,** and the unit that copies does not see it: the two paths beside it are named
  one by one. The copied store opens with the master passphrase.
- **A stack's copy has a sheet too** (`stack.json`): the definition it ran by, what was copied, and the ids
  its files belong to, which another host gives otherwise.

## Every night, and what stays of it

**Decided:** a run at 03:30 by the server's clock, an hour that can be changed. Of each stack's copies the last
of 7 days, 4 weeks and 6 months stay.

- **A night that was missed waits for the next.** Made up when the host comes up, it would stop every service
  by day. After 48 hours without a whole run a host check says so.
- **The last copies of a stack that was removed stay,** for the rule counts days that have a copy. While there
  are fewer than the rule would keep, the oldest stays too.
- **No copy goes that a sheet names which stays,** whatever the rule says of its day: a second run of a day that
  ended before AutoPanel's own copy would else leave the first one's sheet and take its copies.
- **A copy of one stack, made by hand, is counted apart,** and no generation names one.
- **Once a week** the repository's lists are checked, a twelfth of its data read back, and the newest copy of
  AutoPanel's store brought back and opened: a copy that nobody has read is a hope. After a look that failed
  it looks again the next night.
- **The checks say what is wrong and not an error's words,** which can hold a path or an address; whoever may
  not list the stacks is not told their names, nor the folder the copies are in. `backup.status` has it all,
  for an administrator.

## A stack is put back by a reviewed step, which keeps what it replaces

**Decided:** `backup.restore.check` says what would be done, and `backup.restore.apply` does it by that review's hash.
The stack's data is replaced: what its services write, in its folder and in its named volumes. The definition
that is applied now stays.

- **Why the definition stays:** a restore that brought the copy's would take an image's update back without a
  word, and pass by its review. So both must have the same data paths, or the review refuses and names them.
  The review says which images are others now. The fetch may take hours, and the stack is everybody's meanwhile:
  before the stop it is asked once more whether stack and definition are the reviewed ones.
- **The stack runs until the copy is there,** with the owners its files have on this host; then it is stopped for
  some renames on one disk. What it writes until then is not in the copy.
- **Each step is written down before it is done,** and a start of the core goes by the row and by what is there:

| The row says | What a start does |
| --- | --- |
| nothing | The path is as it was |
| `aside` | What is kept, if it got there, goes back |
| `placing`, `placed` | What is in its place goes, once it is known to be the copy: what was there is kept, or nothing was there and the fetched copy is gone. Then what is kept goes back |
| anything else | Nothing is moved, and the restore is stuck |

- **A stack whose restore is stuck stays stopped:** no boot starts it, nobody's start, deploy or apply does, and
  no run copies it, for a database would write on half of its own data and half of the copy's. A host check says
  so. It is a state of the stack, and ends with a restore that is done, or with `backup.restore.leave`, by which somebody says that the data is
  right as it is. One that fails, or is taken back, leaves the stack stuck as it was. Already while the paths are moved, a boot would not start it: a host may lose its power then.

- **A stack that does not come up on the copy gets its own data back.** Waited for is what had not ended by itself
  before: a service that was broken is what a restore may be for.
- **What was replaced stays** under `.kept` in the stacks' folder, root's alone, until `backup.kept.remove`. Of a
  restore that is stuck it cannot be removed: it may be the only whole data there is.
- **Every folder on the way is opened through no link,** and a rename goes over nothing: a stack's user can put a
  link to another stack's data in the place of a folder at any time.
- **Owners are moved each by its own range:** the user, its group, and its sub-ids. What the administrator put there
  as root stays root's, who is the same on every host. Any other id outside them, or beyond
  how many this host gave the stack, is refused before the stack is stopped. Moving an owner takes the set-uid
  bit away, and it is set again. A file's capabilities are not, and the ids in its access lists (POSIX ACLs)
  stay those of the host it was copied on.
- **What was fetched is on the disk before the stack is stopped** (`syncfs`), for restic does not see to that.
- **Data on a disk or subvolume of its own is refused** by the review: a rename does not reach it.
- **restic gets more memory for it,** by the number of files, and is slowed before it is ended
  ([limits](limits.md#every-process-has-a-budget)). The review refuses when the host has less.

## restic runs in a unit that sees what it copies

**Decided:** every command of restic's runs in `autopanel-backup.service`, a transient unit with an empty root.
In it are restic, the one stack's home to read, its cache, and the repository or the way to a bucket.

- **The stack's home is bound whole,** and not the folders in it: a stack's user owns everything in its home,
  and can put a link in the place of a folder at any time. systemd follows a link in what it binds, as root,
  in the host's own tree, and a file of the host's would be in the copy. The home's parent is root's.
  Inside, restic is given the folders by name and follows none; and each is opened through no link first, so
  that a copy never holds a link where the data should be without a word.
- **It may read every file, and nothing more:** one capability.
- **The key and the bucket's credential reach it as files of its own** (systemd credentials). They are on no
  command line and in no environment.
- **A folder needs no network,** and gets none. A bucket gets the host's resolver and the certificates it
  trusts.
- **Its memory is a row of the [budget](limits.md#every-process-has-a-budget).**
- **The name is fixed,** so that two cannot run at once, and one that outlived the core is ended by it.

## Two keys open the repository

**Decided:** this host's own, sealed in the vault, and a recovery key that AutoPanel makes, shows once and
keeps nowhere. Of the recovery key a hash of its last four letters is kept, so that somebody can show that
they have it (`backup.recovery.confirm`).

- **Why not the master passphrase:** a person chose it, and whoever gets at the bucket can guess at it for as
  long as they like, for every stack's data.
- **The old recovery key opens the repository until the new one is confirmed.** A core that ended in between would
  else leave somebody with a key that opens nothing.

| Lost | The host is there | The host is gone |
| --- | --- | --- |
| The recovery key | Nothing: make another | Every copy |
| The master passphrase | The panel's root sign-in | Each stack's data can be put back; the vault's secrets cannot: mail's keys, the drive's files |

## The place is named at a terminal

**Decided:** `autopanel --backups set`, as root. No verb takes a path of the host or a credential, as with the
store. It tries what was typed, makes the repository and the recovery key, and only then names the place, with its
credential, in one step: until then the copies go where they went.

- **A bucket the drive uses is refused,** and the drive is refused the backups': losing it would lose both.
- **A folder must be there, and be root's alone, with every folder above it,** when it is named and before each
  command. Who may write in one of them could put a link in the place of the next, and root's unit would write
  where it leads. One that isn't there is not made: a disk that isn't mounted would look the same.
- **A run and a setting up keep each other out,** by a lock on a file: they share the unit and its secrets.
- **A repository that this host's key does not open is refused.**

## restic is fetched when backups are set

**Decided:** one version, with the published file's SHA-256 in AutoPanel's source. It is fetched by
`--backups set`, or taken from a file (`--restic <file>`) held to the same sum. One that the distribution
has is not used.

- **Why not in the release:** it would nearly double the download of every host, also of those without
  backups.
- **Why not the distribution's:** each has another version, and a host that copies are put back on may have
  an older one than made them.
- **What it costs:** a hole in restic is a release of AutoPanel's. The first run after it fetches the new one.

**In the code:** `core/backup` (the run, the settling, the verbs), `core/services/halt.go` (a stack stopped and
started), `host/backup` (restic and its unit), `app/backup.go` and `app/backupset.go`, `store/backup.go`.
