# Updates

How a host learns that a newer AutoPanel is released.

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
- **The news is `release/news.json`,** newest first. A test refuses a file no release could publish.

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
administrator runs the installer.

**In the code:** `app/update.go`; `TestOffNothingLeavesTheHost`,
`TestANoticeThatIsNotBelievedChangesNothing`, `TestANoticeEditedInTheStoreIsNotBelieved`.
