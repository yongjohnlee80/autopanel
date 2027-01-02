# Updates

How a host learns that a newer AutoPanel is released, and what an upgrade does when it fails.

### A notice is believed only when its signature holds

**Decided:** each release publishes a small file beside its tarballs, `notice.json`, and its
signature, `notice.json.sig`. It says the release's version and date, the mail server's image that
release pins, and the project's news. The core believes one only when an Ed25519 key compiled into
it signed exactly those bytes, and it reads nothing of the file before that.

- **A notice is words.** It names no file to fetch, no command to run and no address. The address
  it is read from is compiled in. The mail server's image in it is shown and decides nothing.
- **It is dropped whole past a bound:** 64 KiB, 20 items, a version that is not `vX.Y.Z`, no date.
- **Two keys at the most** (`internal/notice/keys.go`), so that one can be replaced: its successor
  is compiled in one release before it signs, and the old one is taken out once nothing is signed
  with it.
- **The key is the release workflow's secret,** `AUTOPANEL_NOTICE_KEY`: an Ed25519 seed in base64,
  in the environment of the one step that signs. The step refuses a key whose public half is not
  compiled into that release, and checks what it wrote as a host does.
- **With no key compiled in** a release publishes no notice, and a host asks for none.
- **A pre-release has no notice.** Hosts are not told of one.
- **The news is `release/news.json`,** newest first. A test refuses a file no release could publish, and
  the release stops, before anything of it is published, when its newest item names another version.
  The title has the version as a word of its own: "AutoPanel v1.2.3 is out".

**Why not trust the connection alone,** as the installer does: what a notice says is shown to an
administrator in a panel that is often run as root, once a day, without being asked for. Who holds
a host's connection can keep an old notice in front of it, and cannot put a false one there.

**In the code:** `internal/notice`, `cmd/autopanel-notice`, `.github/workflows/release.yml`;
`TestANoticeIsBelievedOnlyWhenAKnownKeySignedThoseBytes`.

### A host asks once a day and says nothing of itself

**Decided:** the core asks for the newest release's notice at its start and then once a day, unless
the check is turned off. A restart within a day of an answer does not ask again. When nobody
answered, it tries again an hour later.

- **The request says nothing of the host:** no version, no name, the same `User-Agent` from every
  host. It goes to GitHub, where the installer downloads a release, and a redirect is followed only
  over HTTPS to GitHub's two hosts.
- **It is bounded:** 15 seconds for the two files together, 64 KiB, one fetch at a time. The core's
  start does not wait for it.
- **Off means off:** with `sys.update.set {check: false}` nothing leaves the host, at a start, after
  a day or when asked; `sys.update.check` is then refused.
  A fetch that runs is ended and waited for before turning it off answers.
- **The last notice believed is kept,** as it was fetched, and verified again at each start: a
  store edited by hand cannot put one there. A notice takes its place only when it is later, by its
  date and then by its version. What failed since is said beside it (`error`).
- **The daily check is not in the audit log:** nobody did it. Turning it on or off is.
- **`sys.update.get` is an administrator's,** and `sys.status`, which an API token may call, does not
  say whether a host is behind. The news (`sys.news`) is for any role that reads the server's state.
- **A build between two releases counts as the one it follows,** a pre-release comes before its
  release, and a build that names no version is never said to be behind.

**Nothing is installed by it.** The core does not download or run a new version of itself: an
administrator runs the installer. **System → Update…** shows the versions, when the check was last
answered and why it brought nothing, and the one line to run. The line is compiled into the panel and
is the README's: nothing a notice says is shown as a command. The panel reads what the core knows at
an administrator's sign-in and once an hour, and the status bar gains a few words; nothing
blinks or asks.

**The mail server is beside it:** which version runs, which one this AutoPanel has, and whether there
is a newer version or more memory for it. That is read from mail's record and its definition, and the
mail server is not asked. **Mail server…** opens the same review as **Mail → Server → Update…**, which
does ask, and decides. What cannot be read of it is said to be unknown, and never up to date.

**In the code:** `app/update.go`, `internal/ui/update.go`; `TestOffNothingLeavesTheHost`,
`TestANoticeThatIsNotBelievedChangesNothing`, `TestANoticeEditedInTheStoreIsNotBelieved`,
`TestStanding`.

### An upgrade is tried before it is used, and put back when it fails

**Decided:** `install.sh` keeps what an upgrade replaces, starts the new core alone, and asks it
which version it is. When it answers, the upgrade is made to stand: that is written down, and only
then is anything started for use. When it does not, everything is put back as it was, the store
too, and what ran is started again.

| Step, in `upgrade.journal` | What is true | A run that ends here |
| --- | --- | --- |
| `staging` | AutoPanel is stopped; copies are being made; nothing was replaced | what ran is started again |
| `checkpointed` | the binary, the units, the uninstaller and the store are kept, each with its SHA-256 | is taken back |
| `probation` | the new files are going in, or the new core is being asked | is taken back |
| `standing` | decided: the new version is to be used | is finished, never taken back |
| `taking-back` | it is being put back | is taken back again, from the same copies |
| `restored` | all of it is back and checked | only starts what ran; nothing is copied again |
| `stranded` | the version before is back and cannot open its store, which was not kept | stays down, until the store is restored or a later release is installed |

- **Each step is on the disk before it is taken.** The installer takes back its own failure, a
  signal or a lost connection at once. After a power cut the next run of `install.sh` does.
- **A fence keeps AutoPanel down in between.** Each unit has a drop-in, `fence.conf`, by which
  systemd starts it only while `upgrade.fence` is not there: not at a boot, nor by hand. So a host
  that lost its power in the middle comes up with AutoPanel stopped, and serves nothing until the
  installer is run again. **Why not start something:** what is installed may then be half of each
  version, and a store put back under a running core loses what that core wrote.
- **The fence is seen to hold, in systemd and not in the file.** A drop-in of the host's that is read
  later can clear a unit's conditions with an empty `ConditionPathExists=`. The installer asks systemd
  for each unit's conditions, before anything is stopped, once the new units are in, and before
  anything is put back; a host where the fence is not among them is not upgraded.
  systemd reads no drop-in for a unit without a file, and an older release has not all five: for the
  question each missing one gets a file in `/run` that does nothing, and that goes again.
- **A journal that cannot be read decides nothing.** It ends with a line that says it is whole. One
  that is cut short, unreadable or not there while the fence is up leaves everything as it is: no
  unit is started, and no copy is removed. It is a person's to look at.
- **Nothing is copied over a store that may be in use:** every unit is seen stopped first, by what
  systemd says of it.
- **The store is `autopanel.db` with its `-wal` and `-shm`.** Any other file beside it is somebody's own: it is
  not copied, and not touched when the store is put back.
- **Nothing is started on what is not known:** a kept copy that is missing or altered, or a store
  that cannot be put back, leaves AutoPanel stopped, says what is missing and keeps the rest for
  another try.
- **What the decision is about is on the disk before the decision is.** The journal and the installed
  files may be on two file systems.
- **After the decision nothing is taken back.** The new core may have acted outside the host. One
  that answered when it was tried and then does not start is said, with where the copies are.
- **systemd reads the environment file, and nothing else does.** The binary has systemd start a
  program that prints what the file gives it, and goes by that. systemd takes off the spaces around
  a name and a value, joins quoted parts, and goes on over line ends: a second reader that differs in
  one of these would keep no copy of the store the core opens. `AUTOPANEL_STATE_DIR` and PostgreSQL's
  own variables (`PGHOST` and the like) are refused there, for the tools that copy the store would
  not go by them.
- **The release's own binary asks the questions** (`--alive`, `--settings`, `--store-id`,
  `--store-head`, `--store-keep`, `--store-restore`): the one before may lack them. `--alive` answers the process that holds the
  control socket, by the kernel's record, so another core left running is not taken for the new one.
- **It is not done** for a first install, with `--no-start`, or when the release asked for is from
  before a core could be tried; the installer says so.

**In the code:** `install.sh`, from "an upgrade that is taken back"; `app/probation.go`;
`TestAnUpgradeStoppedAnywhereIsTakenUp` stops it at its commands, as a power cut and as a signal;
`TestUnitsThatCannotBeKeptDownAreNotUpgraded`, `TestAJournalThatSaysNothingLeavesAllAsItIs`,
`TestTheStoreIsPutBackOverItsOwnAlone`.

### A new core is first asked what it is, and does nothing else

**Decided:** a new core's first start is `autopanel --probation`, in a unit of its own in `/run`,
made from the release's own core unit and the environment this host gives the core. It brings the store's schema up to date, reads the
routes and the key as a start does, and answers one verb, `sys.alive`, to root. Every other verb is
refused by one name, `sys.on_probation`. It settles nothing that was left half done, runs no pass,
starts no unit, and gives the gate no socket to ask on. It never becomes the working core: it is
stopped, and the core's own unit is started.

- **The trial runs the new core and nothing else.** None of the core's drop-ins is in it: a hook
  before the start, or a service started with it or when it fails, could tell somebody of a version
  that is then taken back. What a host adds to every service, systemd adds to the trial too. So the
  unit is read as systemd has it before anything is stopped, and again before it is started: its one
  command, no hooks, no other service, no action of systemd's on its failure or its end, no session and
  no user of its own, the core's store and environment. Anything else refuses the upgrade and says
  which file it comes from. A variable the host gives every service is no reason to: the core and the
  trial both get it. What moves the unit to another slice is not looked at, for the core has it too.
- **It is made again from the new units,** since a release may give the core another environment.
- **The answer has to say that it is on probation,** beside its version.

**Why:** the store is all of AutoPanel that a start changes, as long as the start reaches nothing
else. A core that had published a DNS record or removed a file from the bucket could not be taken
back by putting back a store.

**What it costs:** the sites are down from the first unit's stop until the new version is in use,
some seconds longer than a plain restart; a large store takes as long as its new scripts do.

### The store is put back from a copy, never by reverting scripts

**Decided:** a SQLite store is kept as its files, copied once the core has stopped. A PostgreSQL store
is kept by `pg_dump` and put back by `psql`, in one transaction with the removal of what is there:
whatever stops it, the store is the one or the other. A revert undoes a script; it does not undo what
a start wrote into tables that were already there.

- **It is put back over the store it was taken from, and no other.** The journal has which one that
  is: for PostgreSQL the cluster's own number, the database and the schema, as the server says them.
  The settings may name another AutoPanel's store by the time an upgrade is taken up, with the same
  tables in a schema of the same name. Nothing is written to that one, and nothing is started.
- **Each connection is bound to that answer, and not only the one that was asked.** PostgreSQL's
  tools connect for themselves, and one connection string can lead two connections to two servers,
  as when the first fails over between them. `pg_dump` is given the snapshot of the very transaction
  that was asked which store it has: another server, or another database, does not know it, and
  nothing is dumped. The restore's own transaction asks once more before it drops anything.

- **The schema has to be AutoPanel's alone.** One that holds another's table, view, function or type
  is refused before anything is stopped: putting it back would undo what they wrote since. So is one
  whose tables somebody else's view, foreign key or publication stands on. The restore itself drops
  no more than the tables: anything else that depends on one stops it, and nothing is changed.
- **The store that is kept is the one the core opens:** a core whose unit reads its settings from
  another file than the installer's, or from the unit itself, or whose state is in another folder,
  is refused.
- **The connection's password is on no command line and in no environment:** the tools read it from
  a file of root's that is removed when they end.
- **With no PostgreSQL client tools on the host,** or with some older than the server, the installer refuses before it changes anything.
  `--without-store-checkpoint` upgrades all the same. When such an upgrade fails after it changed the
  store, the version before is put back and stays down, at a boot too (`stranded`), for it cannot open
  the store. The next run of the installer takes over with a later release, or starts the version
  before once the store was restored from a backup.

**In the code:** `store/checkpoint.go`; `TestAPostgreSQLStoreIsPutBackAsItWas`,
`TestARestoreThatFailsPartWayLeavesTheStore`, `TestARestoreTakesNothingOfOthersWithIt`,
`TestTheConnectionThatWritesIsAsked`, `TestADumpComesFromTheStoreThatWasAsked`,
`TestAStrandedVersionStaysDown`, `TestTheTrialRunsTheNewCoreAndNothingElse`.
