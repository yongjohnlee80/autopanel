# Services

How AutoPanel runs a stack of containers, and what a stack may reach.

## A privileged verb leaves its record first

**Decided:** a verb that changes the host, or reveals a secret, is marked `Privileged` in its
contract. The control socket writes its audit entry before the verb runs, with the outcome
`attempt`. When the verb ends, the outcome becomes `ok` or the name of its error. If the entry
cannot be written, the verb is refused and nothing is done.

**Why:** the core is root, and the audit log is the one place that says what it did. An entry
written afterwards is missing exactly when it matters: when the action failed half-way, or the
core died during it. An entry that still says `attempt` is an action the core did not see finish.

**Why in the socket's handler, not in each verb:** a verb cannot forget it, and a new privileged
verb gets it by setting one field. A socket that offers a privileged verb and has no audit log
refuses to start.

**The subject** of an entry is the `name` the caller sent, with the `service`, the folder an import copies `from` and the review
(`accept`) when the call names them, each quoted and cut short: it is recorded before the verb
has validated any of it.

**In the code:** `internal/module/module.go` (`Contract.Privileged`), `host/control/control.go`
(`handler`, `subject`, `Auditor`), `store/settings.go` (`AuditAttempt`, `AuditResult`);
`TestAPrivilegedVerbLeavesItsRecordFirst`, `TestStacksThroughTheControlSocket`.

## A stack is a compose file, and the core reads it itself

**Decided:** a service is a **stack**: a `compose.yaml` the administrator writes into
`/etc/autopanel/stacks/<name>/`, with a `.env` and configuration files beside it when it needs
them. The core parses the file, checks it, and writes one Podman unit file (Quadlet) per
container. No compose program is installed or run, and Docker is never used.

**Why a compose file:** it is the format people and projects already publish. A service is no
longer a release of AutoPanel: before this, each kind of service was a template compiled into the
binary.

**Why the core reads it itself:** the core is root, and an apply ends with containers running.
A compose runtime would take the whole format, and with it `privileged`, host paths and devices.
The core takes a subset it can check line by line, and what Podman runs is Podman's own standard:
units of the stack user's systemd.

**A key outside the subset is refused by its name,** never dropped: `build`, `privileged`,
`devices`, `pid`, `ipc`, `security_opt`, `sysctls`, `networks`, `secrets`, `configs`, `deploy`,
`extends`, `profiles`, the long forms of `ports` and `volumes`, a `depends_on` condition other
than `service_started`, and anything else the code does not name. What the review shows is all
that the file says. A weaker contract is never put in a stronger one's place.

**The folder is named, never a path.** No verb takes a path, an image or a command: the
definition folder is root's (0700), so writing a stack's definition already takes root.

**`${KEY}` is filled from the folder's `.env` only,** never from the core's own environment. A
variable `.env` does not have is refused.

**`${sealed:stack/<stack>/<key>}` is a value AutoPanel keeps sealed,** for a stack AutoPanel owns
(mail's recovery administrator, for one start of a repair). It is how a secret of AutoPanel's reaches
a container without being in a file an administrator wrote. Its rules:

- it is an environment variable's whole value, in the mapping form; the name is of `[a-z0-9/_-]`,
  beginning with a letter or a digit. Anything else that could be read as one, or as a variable
  named `sealed` (`${sealed:-…}`, `${sealed:?…}`, `$sealed`, one inside a longer value or a
  command), is refused;
- the name must be `stack/<this stack's name>/<key>`, the key one the stack's owner made for it
  (for mail: `recovery` only). A stack nobody owns may reference none, and AutoPanel's own values
  (`mail/apikey`, the Cloudflare token) are outside `stack/` and can never be;
- the review shows it by its name, never its value; the apply reads the value from the vault and
  writes it into the service's generated environment file (0400). A changed value is a changed
  file, and restarts the service; a value the vault does not hold, or a locked vault, stops the
  apply before anything is written.

**In the code:** `core/services/compose.go` (`Parse`, `ParseEnv`, `interpolate`, `sealedRE`),
`core/services/apply.go` (`sealedFindings`, `resolveSealed`);
`TestWhatTheSubsetDoesNotTakeIsRefusedByName`, `TestVariablesAreFilledFromEnvAlone`,
`TestASealedReferenceIsReadExactly`, `TestTheApplyReadsTheValueIntoTheGeneratedFile`.

## What a stack may not do, and what it is warned of

**Refused,** before anything is written: a mount source that is absolute or leaves the stack's
folder (this also refuses a container socket); a capability outside Podman's rootless default
set; a host port below 1024 (the stack's user cannot bind it, and web traffic goes through the
gate); a port another stack has, or that another program listens on; a link in the definition; a
value with a line break (it would become a second line of a unit file).

**The capability list is the code's own.** A host that widened its Podman defaults does not widen
a stack's.

**Warned of,** and shown in the review: an image named by a tag, a port on every address, the
host's network, no memory limit, a writable root, the image's own user, and a value of `.env` in
a command (a container's command line can be read by every user of the host).

**The default is Podman's rootless capability set, not none.** Stock images do not start with
every capability dropped, and those capabilities are held inside an unprivileged user's own
namespace. A stack that draws no warning sets `user`, `read_only`, `cap_drop: [ALL]`, a digest, a
memory limit and loopback ports; the examples are written that way.

**In the code:** `core/services/check.go` (`check`, `defaultCaps`); `TestThePolicyRefuses`,
`TestThePolicyAccepts`.

## A stack is imported from anywhere

**Decided:** the panel's file browser reads the host, and choosing a folder that holds a
`compose.yaml` **imports** it: its definition (`compose.yaml`, `.env`, every `env_file`, every file
under a read-only mount) is copied into `/etc/autopanel/stacks/<name>/`, root's alone, and the stack
records where it came from: the path, when, and the hash of what was copied. Its data folders are
not copied.

**Why a copy, not the path:** the core is root. A stack that pointed at a folder would let whoever
can write that folder (for a folder in a home directory, an ordinary user) decide what root runs at
the next apply, and a moved or deleted folder would break the stack. The copy is root's, the review's
hash still binds it, and the stack runs on if its source goes away.

**Nothing is copied until its review is accepted.** An import is a flow of three steps, and only
the last writes:

1. `services.import` reads the folder, refuses what an import refuses (a bad `.env` line, a missing
   file, a link), and answers what it would copy. It writes nothing and keeps nothing.
2. `services.source.check` with `from` reviews the folder where it is: it is staged as any
   definition is, into a folder only root reaches.
3. `services.add` (or `services.prepare`) with `from` and the review's hash stages the folder again,
   is refused if it is not what was reviewed, and only then writes the definition into the stacks'
   directory, **from the staged copy**: what was reviewed is what is written, whatever the folder
   holds a moment later. The stack's row, its source's record and its plan are written last, in
   one transaction.

So a review that is closed leaves nothing: no folder, no record, no name taken. Before this, the
copy and the record were made at step 1, and an import left at its review blocked its own name.

- **No step remembers the one before.** The call that reviews and the call that accepts each name
  the folder. A note kept in the core between them would have had to be expired, and a stale one
  would have made a later review of the stack read its source in place of its definition.
- **The plan is where a copy turns.** The stack's row, where its definition came from and the
  accepted plan are written together or not at all. Written, the stack is the new definition's and
  a stack like any other: an apply that fails is finished by asking again, and stages the
  definition as written. Not written, the definition is taken out again, or the one it replaced
  is put back, and the store holds nothing of the attempt.
- **Importing never writes over a definition,** under a registered stack's name or one that is
  AutoPanel's own. A folder put in the stacks' directory by hand is still offered under Add…; a
  folder that was only reviewed is not, since nothing of it is there.

**A copy the core stopped in is ended at its next start.** Writing a definition takes several
steps: the new one is built beside the stacks, the one it replaces is moved aside, the new one is
moved in, then the plan is written. So that a stop after any of them can be told from the others:

- **The copy is written down before anything is changed:** a record beside the definitions
  (`.import/<name>.adopt`) of the hash that was accepted and a time, which is what the source's
  record will say once the plan is written. The record is removed last.
- **The time is that attempt's alone.** It is now, or one second after the time the store records
  for the stack's source, whichever is later: never the recorded one. So a source's record that
  says what a copy's record says was written by that copy's plan, and by no import before it of
  the same files, however fast one follows another and whatever the clock does.
- **Which way a copy goes is read from the store.** The source's record says what the record
  beside the definitions says: the plan was written, so what was moved aside is forgotten and the
  new definition stays. It does not: the definition is put back as it was. The answer of the write
  is never taken for it, since a write whose answer was lost may have been made.
- **It is settled at the core's start, and at the beginning of each add, prepare and apply of that
  stack,** under the stack's lock, and never on a read. A copy is refused while an earlier one of
  the same stack is not settled, so what the earlier one moved aside is never dropped for the
  later one's sake.
- **A definition that cannot be put back is said,** with the reason the plan was not written, and
  is put back by the next of those.
- **Going forward never leaves a stack without a definition.** Forward is asked only of a copy
  whose plan was written, and that one's definition is in place. Were it not, the definition
  moved aside goes back in place of being forgotten. Going back removes nothing it could not
  look at first.

**The source can change:** a stack's view says whether its source is the same as what was imported,
changed, or missing. `services.reimport` reads the source again and answers what it holds now,
writing nothing. `services.source.check` and `services.apply` with `source` then review it where
it is, and write it over the stack's definition when that review is accepted: the definition that runs is
the one on disk until then. The caller says only that it means the stack's source; where that is
comes from the record, never from the call.

**What the browser may read:** a listing of any folder (a link is listed, never followed), and the
text of a file inside a stack's folder (one of its parents holds a `compose.yaml`), 64 KB at most.
A preview hides every value of a `.env` file and the value of each line whose key names a secret
(`secret`, `password`, `token`, `api_key` and the like), commented-out lines included. A review of
a folder reads its files into root's staging folder, as a review of any definition does, and
refuses a source that is, or holds, a link out of it.

**The review of a folder outside is a verb of its own.** `services.check` reviews a stack's own
definition, in the stacks' directory, and every role may read it. `services.source.check` reviews
a definition where it is, a folder to import or a stack's recorded source, and is not for the
read-only roles: the core, as root, reads a folder of the host for it and answers what it holds,
which is what an import does. One verb with both would have let a viewer have any folder read by
asking for its review. Found in review. `services.check` asked with a folder refuses the param.

**What an older import left is never removed.** Before an import waited for its review, it built
the new definition as `<name>.<time>` beside the definitions, moved the old one aside as
`<name>.<time>.old`, moved the new one in, and removed the old. A core stopped in that, and
upgraded since, left files that are no adoption's own. Found in review: the start took them for an
adoption to end, and removed a definition moved aside that was the stack's only one.

- What it was still building was never a definition: it is removed, as an adoption's is.
- What it moved aside is not an adoption's to remove, ever. With **no definition in place**, it is
  the stack's only one and goes back. With several and none in place, nothing says which is the
  stack's: none is touched, and the start names them.
- With **a definition in place**, the one moved aside is left where it is, is in nobody's way
  (the stack can be imported again), and is named at every start until a person has put it back
  or removed it.

**Known and left:**

- A stack's source record is not removed when the stack is. It is read only for a registered stack
  of that name.
- A definition someone writes into the stacks' directory by hand under a name whose first import
  stopped is removed when that import is put back.
- This is for a core that stops, not for a host that loses power: the files and the moves are not
  forced to disk before the plan is written, here or where an apply writes a stack's folder. After
  a power cut the file system decides what is left, and a definition that is not the one reviewed
  is refused at the next apply.

**In the code:** `core/services/source.go` (`origin`, `manifestOf`, `importVerb`, `reimport`, `Mask`,
`sourceView`, `Adoption`, `attempt`, `settle`, `Settle`), `core/services/apply.go` (`review`, `run`),
`store/services.go` (`Accept`), `host/services/stage.go` (`StageSource`, `StageSourcePaths`),
`host/services/source.go` (`Browse`, `Preview`, `Adopt`, `Adopting`, `Unsettled`, `Settle`,
`Restore`, `entryOf`, `putBack`, `LeftAside`), `core/services/apply.go` (`checkOwn`, `checkSource`),
`app/core.go` (the settle at the start);
`TestAStackIsImportedFromAnywhere`, `TestAnImportThatIsQuitLeavesNothing`,
`TestAReimportKeepsTheDefinitionUntilItsReviewIsAccepted`, `TestWhatIsWrittenIsWhatWasReviewed`,
`TestAnImportIsUndoneWhenItsPlanCannotBeWritten`, `TestASourceIsPutBackWhenItsPlanCannotBeWritten`,
`TestAnImportTheCoreStoppedInIsEndedAtItsNextStart`,
`TestAnApplyEndsTheAdoptionBeforeItBeforeItBeginsAnother`,
`TestAPlanWrittenIsNotUndoneBecauseItsAnswerWasLost`,
`TestAnImportOfTheSameFilesInTheSameSecondIsNotTakenForTheOneBefore`,
`TestADefinitionThatCannotBePutBackIsSaidAndPutBackLater`, `TestAnAcceptedPlanIsWrittenWholeOrNotAtAll`,
`TestAFolderIsTakenOnlyForANameThatIsFree`, `TestAFolderIsStagedWhereItIsAndWrittenOnlyWhenAdopted`,
`TestAnAdoptionKeepsWhatItReplacesUntilSettled`, `TestAnAdoptionStoppedAnywhereIsFoundAndGoesBackWhole`,
`TestAnAdoptionThatFinishedGoesForwardOrBack`, `TestGoingForwardNeverLeavesAStackWithoutItsDefinition`,
`TestGoingBackTakesNothingItCannotSeeForAbsent`, `TestAPreviewMasksSecrets`.

## A review comes first, and an apply names it

**Decided:** `services.check` answers a review: every file that defines the stack, by its hash;
each container it would run; and what the policy refuses or warns of. The review has one hash
over all of it. `services.add` and `services.apply` take that hash (`accept`) and are refused
when the definition is no longer the one reviewed.

**Why every file:** an edit of `.env` can turn a loopback port into a public one, and an edit of
a mounted configuration file changes what runs, without a byte of the compose file changing. So
the hash covers `compose.yaml`, `.env`, every `env_file` and every file under a read-only mount.

**An apply works from a staged copy.** It reads each file of the definition once, into a folder
only root reaches, hashes what it copied, and applies that copy. There is no gap between what was
hashed and what runs.

**Which ports are free is a fact of the moment:** the review reads it, and the apply reads it
again under one lock before it claims them.

**In the code:** `core/services/manifest.go` (`Manifest`), `core/services/apply.go` (`review`,
`run`), `host/services/stage.go` (`Stage`, `StagePaths`); `TestAStackIsReviewedThenAdded`,
`TestADefinitionIsStagedThenCommitted`.

## An apply never writes a stack's data

**Decided:** the files of a stack are of two kinds, told apart by the compose file. **Managed:**
`compose.yaml`, `.env`, every `env_file`, and the source of every read-only mount; an apply
replaces them. **Data:** the source of every writable mount; an apply makes it when it is not
there, and never writes, replaces or deletes it afterwards.

**Data stays data.** A path that was data, or that is in the stack's folder and was not put there
by an apply, is never made a managed file: a definition that would do so (the same mount turned
read-only, a read-only mount of a folder inside it) is refused. Otherwise one edit of a compose
file would have an apply copy an old seed over a live database.

**Putting data back** is a reviewed step that keeps what it replaces
([Backups](backups.md#a-stack-is-put-back-by-a-reviewed-step-which-keeps-what-it-replaces)). No other verb
overwrites data. `services.prepare` exists for the first time: it makes the stack's user, copies
its definition and pulls its images, and starts nothing, so the data can be put in place before
the first start.

**`stack/.autopanel/` is the core's own:** the files it generates. It is never data, never in a
review, and never a mount's source.

**In the code:** `core/services/check.go` (`managedPaths`, `dataPaths`, the `data-overlap`
refusals), `host/services/stage.go` (`commit`); `TestAnApplyNeverWritesData`,
`TestPrepareStartsNothing`.

## An apply removes what the file no longer has, and can be finished

**Decided:** before an apply changes the host it records, with the stack's row, everything the
stack had before together with everything the apply may make. When it ends, that record is
replaced by what was applied. An apply that fails leaves the record, and the stack is shown as
incomplete, with the step it stopped at. It is written once more when the images are there, before
any service changes, so that a core that stops in an apply leaves what it was about to start too.

**Why:** an apply writes unit files, and a unit file on disk starts at the next boot. A service
the new file no longer has is stopped and its unit deleted. A service that a failed apply added,
and that the administrator then took out again, has a unit on disk that nothing applied names:
only the record of the failed apply knows it. The record is kept whole through any number of
failures, until an apply finishes.

**A failed apply is finished by applying again,** never by the core on its own: a stack does not
start with nobody asking.

**An apply restarts what its change touches:** a container whose unit, image digest, or a
managed file it mounts or reads differs from what was last applied. A changed configuration file
leaves the unit's text as it was, and a file mounted into a container keeps showing its old
content after it is replaced, so without the restart what was reviewed would not be what runs.
"Changed" is measured against what was applied, never against the disk, which after a failure
already holds the new files. **It restarts as well what an apply that did not finish may have
started,** though nothing differs from what was applied: another image may run there, and a start
leaves what runs. Each such plan names the services that the ones before it may have started.

**In the code:** `core/services/apply.go` (`run`, `base`, `sameInputs`), `core/services/manifest.go`
(`Pending`, `mayRun`, `union`); `TestGoingBackAfterAStartThatALaterPlanReplaced`, `TestAnApplyRemovesWhatTheFileNoLongerHas`, `TestARetryRestartsWhatChanged`,
`TestAnApplyRestartsWhatItsChangeTouches`.

## An image runs by its digest

**Decided:** a pull resolves the image's reference to a digest, the digest is recorded, and the
unit names the image by it. An apply pulls only an image whose reference is new or changed;
a deploy (`services.deploy`, or `services.pull` by its older name) is the one act that asks the
registry what a tag points to now.

**Why:** a unit that names a tag can run another image after any restart that pulls. And an apply
that changes only configuration must not change an image the review did not show.

**A pull runs as a unit of the stack user's own systemd,** not as a child of the core: unpacking
an image takes more memory than the core's limit allows.

**In the code:** `core/services/apply.go` (`run`), `core/services/deploy.go` (`pulled`),
`core/services/units.go` (`containerUnit`), `host/services/host.go` (`Pull`).

## A deploy is watched, and taken back

**Decided:** `services.deploy` pulls a stack's images again, restarts what moved onto the new
image, and watches it. A service is up when its container runs the image that was asked for, in a
start of its own, for 15 seconds without a restart, and is healthy when it has a health check.
One that is not up in time (two minutes, or `wait`, 30 to 600 seconds) has the whole deploy taken back: the units
before are written again, their services restarted, and watched the same way.

**The call answers at once, and the deploy is the core's.** It runs under the core's own time, so
a caller that goes away changes nothing; `services.deploy.get` says how it stands.

| Outcome | What runs |
|---|---|
| `running` | it has not ended |
| `stayed` | the new images |
| `unchanged` | what ran before; nothing was written. `why` says what stood in the way, if anything did |
| `taken back` | the images before, and `why` |
| `not put back` | not known: the way back failed too. The next start of the core tries again, or `services.deploy.resolve` does |
| `kept` | what a person kept, as it was found |

**What undoes a step is on record before the step.** The deploy is in the stack's row from its
admission, with the units before it; its plan is there before a unit is written; and it leaves the
row in the same statement that records what is applied. A core that stops in between finds it at
its next start, and judges it by the units that are installed and by what runs. While it is there
the stack takes no other change (`services.deploying`).

**The images a stack runs are kept under a name of AutoPanel's own,** `<repository>:autopanel-kept-…`,
given before anything is pulled, by an apply too. An image is found by its digest only in a repository it has a
name in, and a pull that moves its tag takes that name away: without another one the unit before
could not start again with no registry, and a prune would delete its image. The name is in the
image's own repository, because under any other one the digest does not find it. `podman image
prune --all`, run as a stack's user while a deploy has restarted its services, still deletes it.

**Images are compared by their id, not their digest:** one image can be in the storage under
several digests, and a container names one of them.

**A stack has an id of its own,** random and never given twice. Every write of a deploy names it,
so a deploy of a stack that was removed changes nothing of another added under its name.

**A start is told from the one before by its id.** A service behind one it needs waits for its turn
in a restart, and shows how its old start ended meanwhile: `failed`, for a program that ends with a
status of its own when it is told to stop. That says nothing of the new image.

**Two host checks say it:** `stack-deploy-failed` names a stack whose deploy was taken back, until
one stays; `stack-deploy-not-put-back` one whose way back failed too. The audit log has each
deploy's end, with the images it moved.

**What is not promised:** no moment without the service. The restart is a restart, and a way back
is a second one. And data the new image changed is not changed back.

**In the code:** `core/services/deploy.go`, `store/services.go` (`EndDeploy`), `host/services/host.go`
(`Seen`, `Keep`); `core/services/deploy_test.go`.

## A private registry's credential is the stack's

**Decided:** `services.registry.set` keeps the user and the secret a stack's images are pulled from
a private registry with. They are sealed in the vault under the stack's name, given to that stack's
pulls of that registry and to nothing else, and gone when the stack is removed. No verb answers the
secret, the review names the registry only, and no definition can refer to it.

**It can be set as soon as the definition is there,** before the stack is added: its first apply
pulls.

**How Podman is given it:** as a file for that one pull, in the runtime directory of the stack's
user, which is memory. Only that user reads it. The pull is a unit of that user's systemd, and the
unit takes the file away as it ends, so it goes also when the core stopped in the pull. Nothing is
written into Podman's own configuration.

**With the vault locked nothing private is pulled,** and a deploy says so and changes nothing. The
containers need no credential to start: they run images that are there.

**From the command line the secret comes on stdin,** `autopanel --call services.registry.set - <
param.json`, as a command line is kept by process listings and the shell's history.

**In the code:** `core/services/registry.go`, `app/registry.go`, `host/services/host.go` (`pull`,
`authFile`).

## A stop is remembered

**Decided:** a service stopped through AutoPanel stays stopped across a boot, whatever its
`restart` says, until it is started. Its unit is written without its `[Install]` section, and the
stop is in the stack's row. Stopping a service also stops, and records, every service that
depends on it; starting a service whose requirement is stopped is refused.

**Why the dependants too:** `depends_on` becomes `Requires=`, and a unit that starts pulls in what
it requires. A dependant left enabled would start at the next boot and start the stopped service
with it.

**A stopped unit may read `failed`:** a container that ends on the stop signal with an error code
leaves its unit so. The panel shows a recorded stop as stopped, whatever systemd calls it.

**In the code:** `core/services/module.go` (`stop`, `start`, `remember`, `unitFiles`),
`core/services/check.go` (`dependants`); `TestAStopIsRememberedAndCoversWhatDependsOnIt`.

## Each stack is its own user, under rootless Podman

**Decided:** a stack named `chat` runs as the system user `ap-chat`, which has no login shell and
no password. Its directory, `/var/lib/autopanel-services/chat`, is that user's alone. Its
containers run under that user's own Podman, started by that user's own systemd from the unit
files in its directory. The containers of one stack share a network of their own, and reach each
other by service name.

**Why rootless, per user:** a container that is broken out of lands in an unprivileged user that
owns one directory. It cannot read the store, the keyfile or another stack's files. There is no
daemon with root's rights for it to talk to.

**Why units of the user's own systemd:** the stack starts at boot, restarts when it fails and is
limited in memory by the same machinery as everything else on the host, and AutoPanel keeps no
process of its own watching it.

**The user's Podman namespace is made by the user's own systemd, never by the core.** A user's
Podman keeps one process alive that holds the user namespace its commands join. Making that
namespace takes a set-uid helper, and the core runs with no new privileges: a command the core
starts itself can join the namespace and cannot make it. A stack's units make it when they start
at boot. A user that runs no container has none after a boot (the site's builder between builds,
a stack that is stopped), so before the core asks a user's Podman anything it checks that the
process is alive, and has that user's systemd make the namespace when it is not. A file left by a
process that is gone, or a number another user's process has taken, counts as none.

The file that names the process is in a directory its user may write, and the core reads it as
root. So the core reads it as a stranger's: it follows no link on the way, waits for nothing it
opens, takes a regular file only, and reads no more than a number's length. A link to a device, a
FIFO, or a file without end in its place counts as no namespace, and costs the core neither
memory nor time.

**What every unit gets, whatever its file says:** no new privileges, and a start that is tried
again every ten seconds for as long as it takes (a unit whose address is not there yet after a
boot would otherwise run into systemd's start limit and stay failed).

**`user: "U:G"` makes the container's user the stack's user on the host,** so what it writes is
`ap-<name>`'s. Without `user`, the image's own user applies: when that is root, it is the stack's
user on the host; when it is not, it is one of the stack user's subordinate ids.

**A value that `.env` filled goes to the container through a file,** never through the unit's
`Environment=`: that would put it on `podman run`'s command line, which every user of the host
can read.

**What is not promised:** a stack's private network keeps other stacks' containers out of it. It
does not keep the stack out of what the host publishes, another stack's published ports
included, and a `network_mode: host` container shares the host's network outright. The review
says so, of every stack.

**A service on the host's network publishes nothing,** so its `ports` only declare what it
listens on: they are claimed, checked and shown like published ones, and write no `PublishPort=`.

**What is kept:** the store holds what was applied: the definition by its hashes, the units, and
the digests. Whether a container is running is read from systemd when asked, never kept.

**In the code:** `core/services/units.go` (`units`, `containerUnit`, `word`),
`host/services/host.go` (`namespace`, `namespaceUp`, `readOwn`); `TestAStackBecomesItsUnits`,
`TestAUnitWordIsWrittenSoTheContainerGetsItAsItIs`, `TestANamespaceIsOneWhoseProcessLives`,
`TestTheNamespacesFileIsReadAsAStrangers`.

## The row comes first

**Decided:** an add writes the stack's row, in the state `deploying`, and the record of what it
may make, before it touches the host. The row becomes `deployed` when the units have been asked
to start.

**Why:** an add that fails half-way, or a core that dies during one, leaves a row the panel
shows. `services.apply` finishes it and `services.remove` clears it. Without the row there would
be a user and a directory nobody knows about.

**Removing** ends the user's systemd, and every unit with it, and deletes the user, then the row.
Each step tolerates the one before having already happened, so a removal that was interrupted is
run again. Without `purge` the directory, with the stack's data, is kept, as root's and closed,
under a name no later stack takes: a deleted user's number may be given to another user later.
The definition folder is never deleted.

**A row an older AutoPanel made from a template** is shown, and can only be removed.

**In the code:** `core/services/apply.go` (`run`), `core/services/module.go` (`remove`),
`host/services/host.go` (`Uninstall`).

## Files are written inside the stack's directory, whatever is in it

**Decided:** the core writes a stack's files through a handle on the stack's directory that no
path can leave (`os.Root`), and moves each file into place after writing it beside its place. It
reads a definition the same way, and follows no link in it.

**Why:** the directory belongs to the stack's user. If that user were taken over, it could put a
link where the core is about to write, and a write by root that followed it would land anywhere
on the host.

**In the code:** `host/services/host.go` (`writeFiles`), `host/services/stage.go` (`commit`,
`linked`); `TestFilesStayInsideTheServicesDirectory`, `TestALinkInADefinitionIsNotFollowed`.
