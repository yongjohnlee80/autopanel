# Memory over time

What each part of AutoPanel, and each stack's service, held in memory, and what was ended for it.
What each may hold is in [Limits](limits.md#every-process-has-a-budget).

## It is kept by the hour, for 30 days

**Decided:** every five minutes of the clock the core reads each running unit's cgroup, and keeps one
row an hour for each in AutoPanel's own store: the highest charge, the highest working set, the
highest swap, how many processes the kernel killed, and how often the unit was held at its
`MemoryHigh`. `sys.memory.history` answers it, and the host checks read it. In both, a stack's
services are told to those who may list the stacks, and to nobody else. A stack that is made again
under its name begins its own history.

- **Two figures, each for its own question.** The peak counts the page cache, as the limit does: it
  says how near a unit came. The working set leaves the cache out that the kernel can take back: it
  says whether a unit grows.
- **Why not `systemctl show`:** its peak and its result begin again when a unit restarts, seconds
  after a kill.
- **Why not an outside tool:** it is one more process on the small servers this is for.

- **The panel draws a month from a summary,** `sys.memory.summary`: a row a component, with the highest
  of each day. Every hour of a month for some stacks is megabytes, for a picture thirty marks wide.
  **System → Metrics…, Memory, 30 days…** shows it; what needs a look is the host checks' to say.
  - Its days are UTC's, thirty with today, and all it says is of those days alone: nothing of the
    day before, and nothing ahead of now, which a clock that was put back leaves behind.
  - **Processes killed, and the component's own ends, are two figures:** a command the core ran is
    killed while the core goes on, and an end is told by the journal alone.
  - What it held is told with the time it was read. One that was not in the last round is "not read",
    and not "stopped": its figures may have been unreadable.

## A peak is told from its own increase

**Decided:** `memory.peak` is read and never written. It only rises while a cgroup lives. So when it
rose between two readings of one hour, the new value is exactly the highest of that time. When it did
not, the highest is not known: the row takes the charge of the moment and says `sampled`.

- **A `sampled` hour is not an all-clear.** A later peak that stays under an earlier one of the same
  start is not seen. The check's advice says so.
- **A unit that ended after its last reading** leaves that hour `sampled`: what it held until then was
  not read.
- **Why it is not started again each round:** kernels before 6.12 refuse that. One way on every host
  means that a check says the same on each.
- **Over an hour that was missed** the increase is real and its hour is not known. It is given to
  none, and a count of kills is kept with the two times it lies between (`late`).
- **A reading less than ten seconds after the hour closes the hour before,** for a unit that was read
  in it: no reading is at the hour exactly.
- **What a reading counts from is kept in the store** with the boot and the cgroup's number, in one
  transaction with the hour. So a restart of the core counts nothing twice, and a round that the
  store refuses is made good by the next.

## What was killed is told as "at least"

**Decided:** the kernel's count in the unit's cgroup and systemd's entry in the journal see the same
event, and either can miss one. They are not added. For the 24 whole hours before this one, and this
one so far, `memory-killed` says the greater of the two.

- **The audit log has the first kill of a component in an hour.** One that is killed at each of its starts
  would fill it.
- **A unit that ended for memory is told beside it.** That is another event: its process may have been
  killed just before.
- **A container's end does not say why:** Podman is its main process and is not what the kernel killed,
  so the unit ends with `exit-code`. The entry of the kill does say it.
- **Only systemd's own entries count.** Any program can write one with systemd's id and a unit's name.
  The journal's own fields say who did: the host's systemd, or the systemd of a stack's user.
- **A place in the journal that is gone** is not told by `journalctl`, which goes on from the oldest
  entry. So the entry at that place is asked for first, and when it is another, `memory-gap` says for
  which time nothing was read.

- **Blindness is said.** When the units or the journal were not read for more than two rounds,
  `memory-blind` names which, and since when. A host that keeps no journal has that for good.
- **At most 200 kills and 200 ends of a component an hour are kept.** A stack's own systemd may say what
  it likes of its own services, and is not to fill the store by it.

## When a unit is said to grow

**Decided:** when the highest hour of each of the last three whole days is above that of each of the
three days before, by more than a tenth and more than 8 MiB. With less than a week of hours, or a day
on which the unit did not run, nothing is said. A server that is busy on weekdays is silent, and a
leak of 1 MiB an hour is said in its eighth day.

**In the code:** `core/memory`, `host/memory`, `store/memory.go`, `app/memory.go`;
`TestAPeakIsTheHoursItRoseIn`, `TestAMissedBoundaryGivesAPeakToNoHour`,
`TestTheCountsAreJudgedApartFromThePeak`, `TestACursorThatIsGoneLeavesAGap`.
