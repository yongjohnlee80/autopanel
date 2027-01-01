# Users, roles, two-factor and API tokens

Who may log in to AutoPanel, what each person may do, and how scripts call it. What is here is
what the code relies on.

## Users have one of five roles

**Decided:** every panel user has a role, `admin`, `operator`, `mail`, `viewer` or `member`. Each verb is
allowed to a role by its contract: its **area** (`sys`, `sys.admin`, `gate`, `certs`, `services`,
`mail`, `mail.admin`, `auth`, `site`, `site.admin`, `drive`, `drive.admin`), whether it **mutates**, and
whether its answer is **sensitive**.

| Area | admin | operator | mail | viewer | member |
|---|---|---|---|---|---|
| sys (status, metrics, ports, one's own preferences) | all | all | read | read | own preferences |
| sys.admin (the gate's settings; the firewall when it lands) | all | none | none | none | none |
| gate (routes, domains) | all | all | read | read | none |
| certs | all | read | none | read | none |
| services (stacks) | all | all | none | read | none |
| services.deploy (the deploy of a stack, and how it ended) | all | all | none | none | none |
| mail (domains, accounts, records) | all | all | all | read | none |
| mail.admin (setting mail up, repairing it, saying whose a mailbox is) | all | all | none | none | none |
| auth (users, tokens) | all | own account | own account | own account | own account |
| drive (one's own folders and files, and what is shared with one) | all | all | all | all | all |
| drive.admin (the bucket, turning the drive on, quotas, removing a drive) | all | none | none | none | none |

- **Read** means a verb that changes nothing and is not sensitive.
- **Sensitive** is the default: a verb nobody marked is kept from the read-only roles, so a new
  verb fails closed. Stack logs (a journal can hold a secret a service printed), the file browser and
  preview (the host's files), login sources (people's addresses) and the audit log are sensitive:
  the admin's and the operator's only. Every other read verb is marked plain, one by one.
- **The drive is every role's.** What a caller may do to a folder or a file is decided by the
  drive's own table, by owner and share, and the role gives nothing there, an administrator's
  included ([The drive](drive.md#who-may-do-what)).
- **Own account** is `auth.whoami`, changing one's own passphrase, one's own two-factor, and one's
  own API tokens.

**Why five:** a mail manager should reach Mail and nothing else, a viewer should change nothing,
an operator runs the services without administering the host, and a member is a person with a
mailbox and a drive who reaches nothing of the server. A member makes no API tokens: a token
reaches no mailbox or drive yet, and one of a demoted owner's falls to a member's, which reaches
nothing. A member's own mailbox and drive come with the browser applications, and are checked by
owner, not by area. Composed permissions were set
aside until a job fits none of these.

**A sixth role is a token's and no user's: `deployer`.** Such a token names one stack. It may call
`services.deploy` and `services.deploy.get` for that stack and no other verb, those every signed-in
caller has among them.
- **The limit is decided before the table of roles,** after what ends a token and after a disabled
  owner. When its owner's role could no longer make it, the token is refused whole: it does not
  become a reader, as a demoted owner's other tokens do.
- **Which stack is checked where the name is resolved,** on the row the verb then acts on, with the
  caller read again from the store (`OnStack`). Another stack, a name no stack has and a caller that
  cannot be read are one answer, `auth.forbidden`.
- **The token holds the stack's own id, not its name,** and goes with the stack in the same
  statement. Another stack added later under the name is not it.

**How it is checked:** the control socket asks the auth module on every call. The session holds
only who logged in (`user:7`, `token:12`), never a role: the role, whether the user is disabled,
and whether a token is revoked or expired are read from the store at each call, so a demotion takes
effect at the next one. A refusal is `auth.forbidden` and says nothing about whether the thing
asked for exists; it is on the audit log. A socket with verbs that change things refuses to start
without this check. A test holds every verb's area, mutation and sensitivity in one table, so no
verb lands without a decision on each.

**What this is on the control socket:** only root opens it, so roles there are guard rails (an
operator cannot drop the Cloudflare token by a slip) and accountability (the audit log names who),
not a boundary against someone who is root on the host. They become a boundary on the HTTPS
surface, which will serve only public verbs with the same roles and tokens.

**In the code:** `internal/auth/policy.go` (`Allows`, `Effective`), `internal/module` (`Area`,
`Discloses`), `host/control/control.go` (`Authorizer`), `app/policy_test.go` (the table).

## Only admins hold the master key

**Decided:** an admin's login is a passphrase slot, a copy of the master key sealed under the
admin's passphrase, as root's has always been. Every other user's login is an argon2id verifier,
which opens nothing. A non-admin's login therefore never unlocks the vault.

- Making an admin needs the vault open and a passphrase the admin chooses for them; demoting one
  drops the slot and sets a verifier. Either way the user must change the passphrase at the next
  login, and until then every verb but the passphrase and two-factor enrolment is refused.
- The last admin, and root (the user `--init` made), can never be demoted, disabled or removed;
  the store checks it in the same transaction as the change.
- Removing an admin removes its slot; the master key itself is not re-keyed.
- A passphrase is refused when it is shorter than 12 characters, holds the user's name, or is on a
  list of the 10,000 most common passwords embedded in the binary.

**Why:** the master key opens every sealed secret (the Cloudflare token, Stalwart's administrator,
certificate keys). A helper who manages mailboxes has no need of it.

**In the code:** `internal/auth/auth.go` (`checkPassphrase`, `loginOf`, `Weak`),
`internal/auth/verbs.go` (the `auth.user.*` verbs), `store/users.go` (the last-admin guard),
`internal/auth/data/common-passwords.txt`.

## Two-factor: TOTP, and one answer for every failure

**Decided:** any user may enrol a TOTP authenticator app (RFC 6238: SHA-1, 6 digits, 30-second
steps, one step either side). Its secret is sealed under the master key; ten recovery codes are
stored as SHA-256 hashes. A code is spent once: the last step used is written by a conditional
update, and a recovery code is deleted by its hash, so two logins at once cannot both use one.

- **The login always sends a code** (empty without two-factor), and every failure (no such user,
  a wrong passphrase, a missing or wrong code, a disabled user) is the one `auth.bad_login`, after
  the same cost, and counts toward the lockout. An answer that said "now the code" would say the
  passphrase was right.
- **The vault is unlocked only after the second factor passes:** an admin's right passphrase with a
  wrong code leaves a locked vault locked.
- A non-admin's secret is opened through the vault, so while it is locked a non-admin with
  two-factor cannot log in. The login screen says the vault is locked before anyone types, so they do
  not spend their tries finding out.
- Turning two-factor off takes a current code. An admin can turn it off for another user who lost
  their phone and codes (`auth.totp.disable` with the user's name).
- The panel warns on Users while any admin has no two-factor.

**In the code:** golib's `auth/totp`, `internal/auth/totp.go`, `internal/auth/verbs.go`
(`secondFactor`, the `auth.totp.*` verbs).

## Login limits

**Decided:** every attempt is on the audit log before it is checked; one derivation runs at a
time; a user's wait doubles from 1 second to a minute; ten failures in a row lock the account for
15 minutes, kept in the store so a restart does not lift it. A name with no account is tracked the
same way in memory, so a locked account and an invented name cannot be told apart. An admin can lift
a lock. Root on the control socket is slowed, never locked: whoever could lock root out there is
root already.

**In the code:** `internal/auth/verbs.go` (`waiting`, `failed`), `store/users.go`
(`RecordFailure`).

## Sessions end

**Decided:** a login lasts 12 hours at most, enforced by the daemon, and the panel asks for it
again after 30 minutes with no key from its person (its own five-second reads do not count). A
secret shown on screen (a two-factor secret, recovery codes, a new token) leaves the screen with the
sign-out.

**In the code:** `internal/auth/users.go` (`SessionMax`), `internal/ui/auth.go` (`idleAfter`,
`signOut`).

## API tokens

**Decided:** a user makes tokens for scripts, each with a name, a role no higher than its own
(viewer unless asked), and a lifetime of 90 days by default and a year at most, never without an
end. A token is `apt_<id>_<secret>`, the secret 43 base62 characters (more than 256 random bits);
only its SHA-256 is stored, and it is shown once.

- At every use its role is capped by its owner's role then: a demoted owner's tokens fall with it,
  a disabled or removed owner's stop.
- A token never manages users, tokens or passphrases, so a leaked one cannot make a lasting one.
- An owner told to change its passphrase keeps its tokens: that rule is the passphrase login's, and
  a script cannot answer it.
- Over HTTPS a token is checked at every call ([The HTTPS API](api.md#the-core-decides)): a good
  one writes nothing, and failures are audited twenty times a minute at most.
- A token's id is never locked after failures: the id is the visible part, and locking it would let
  anyone stop every token. Failures are audited, and a burst raises an alarm.
- The CLI reads it only from a file that is the caller's and mode 0600:
  `autopanel --call --token-file <file> <verb> [json]`. Never from the command line or the
  environment, which leak into process listings and logs.
- Each call names `token <name> of <user>` on the audit log.

**In the code:** `internal/auth/verbs.go` (the `auth.token.*` verbs), `app/login.go`
(`tokenLogin`), `app/main.go` (`--token-file`).

## Browser sessions

**Decided:** a person signs in to the browser applications with the login that exists (name,
passphrase, second factor, one answer for every failure) and gets a session the store keeps. The
browser holds only a random id, in a cookie its scripts cannot read.

- **A session** is found by the SHA-256 of its id; the id itself is never stored. A second token,
  which a page sends with every change, is an HMAC of the id under a key the store keeps: the same in
  every tab, never stored, and not computable from the store alone.
- **A new id at every login.** An id that came with the login request is ended first, whoever's it
  was: nothing set before a login survives it.
- **A session belongs to the host it was made on,** the app host or the admin host, and is refused
  on the other. On the app host it lasts 12 hours at most and 30 minutes idle; on the admin host 8
  hours and 15 minutes. Its last call is written at most once a minute. A user holds ten at most;
  the oldest goes for an eleventh.
- **What ends sessions:** signing out ends that one; disabling a user, changing its role, resetting
  its passphrase or removing its second factor end all of that user's; changing the passphrase ends
  all the user's others, and the one that made the change stays. A lockout does not end a session
  that is open. A user lists their sessions and ends any (`auth.session.list`, `auth.session.end`).
- **The browser login never opens the vault.** An admin's passphrase is checked by opening its key
  slot, and the master key that yields is cleared before the check returns. The second factor's
  seed is read through the vault the host's keyfile opened, so with the vault locked a user with a
  second factor cannot sign in from a browser, and the answer is the same failure.
- **Its failures are counted apart from the console's.** Ten bad browser logins lock a name for
  browser logins only, root included: nobody on the internet can lock an administrator out of the
  panel at the host. One browser login is verified at a time and four may wait; a sixth is refused
  at once, so a console login waits for at most one browser derivation.
- **A credential is never made without the passphrase.** Making a token, starting two-factor and
  removing it ask for the caller's passphrase again, on the console as from a browser. From a
  browser a wrong one counts as a failed browser login, so a session cannot guess faster than the
  login allows.
- **A session verb** is one a contract marks `Session`; a token's are marked `Public`. The
  self-service verbs (`auth.whoami`, `auth.passphrase.change`, `auth.totp.*`, `auth.token.*`,
  `auth.session.*`) are session verbs only: a token never reaches them. From the app host a person
  acts on their own account only, whatever their role: managing others is the admin host's.

### The application hosts

**Decided:** the browser applications are served on two host names of their own, each off until
`sys.app.set` names it: the app host (mail and drive) and the admin host (the admin application).
Each is under a registered domain, and no route, site, mail server or API may hold it, nor the two
the same name. Every call a page makes is then same-origin, and no cross-origin rule is ever
needed. A browser keeps one host's cookie from the other, so a flaw in webmail cannot ride an
administrator's session.

| Request | Answer |
| --- | --- |
| `POST /v1/session` `{name, passphrase, code}` | `200 {csrf, user: {id, name, role, must_change}, apps, expires_at}` and the cookie; every failure the same `401` |
| `GET /v1/session` | `200 {user, expires_at}` for a live session; `401` otherwise |
| `POST /v1/session/csrf` | `200`, as the sign-in's: the second token again and whose it is, in one answer, for a reload or another tab; nothing is written |
| `DELETE /v1/session` | `204`; the cookie is cleared |
| `POST /v1/call/<verb>`, `GET /v1/contracts` | as on the API's host, with the session in place of a token |

- **The cookie:** `__Host-ap_session=<id>; Path=/; Secure; HttpOnly; SameSite=Strict`, with no
  `Domain` and no lifetime: it ends with the browser, and at the server's limits. The id is never
  in a body or a URL. Signing out clears it with every attribute and `Max-Age=0`.
- **A change needs three things:** the cookie, the second token in `X-AP-CSRF`, and a request the
  browser marks as same-origin: `Origin` names the host the request was sent to, and
  `Sec-Fetch-Site`, when the browser sends it, is `same-origin`. A request with no `Origin` is not.
  Every call a session makes is held to the same rule, reads included. A sign-in from another
  page is refused before it costs a derivation.
- **The gate decides nothing with them.** It passes the cookie's value, the header, `Origin`,
  `Sec-Fetch-Site`, the method and the `Host` header to the core, which checks them. No
  `Access-Control-*` header is ever sent, and every answer is `Cache-Control: no-store`.
- **One credential a host:** a token on an application's host is `401`, and a token with a cookie
  is `400`. A session is refused on the host it was not made on.
- **Who may reach a host at all:** `allow` names source ranges for the app host, and none means
  anyone; `admin_allow` names them for the admin host, and **none means nobody**: the admin
  application is off the internet until the administrator says where it may be used from. The gate
  refuses any other address before it reads a body.
- **The admin host is the admin's and the operator's:** another role's sign-in there fails like any
  other, and a demoted user's session there ends at its next call. Only the admin host serves the
  host's own areas (`sys`, `sys.admin`, `gate`, `certs`, `firewall`, `services`, `mail.admin`,
  `site.admin`) and the management of users; a session of the app host never reaches them, whatever
  its role.
- **A user who must change the passphrase** may call only `auth.passphrase.change`.
- **Sign-ins are limited before the core hears of them:** 5 a minute from an address (IPv6 by
  /64), a burst of 5, then `429` with `Retry-After`.
- The applications' own files are a later step: until then every other path on these hosts is
  `404`.

**In the code:** `internal/auth/session.go` (`Sessions`), `internal/auth/browser.go`
(`BrowserLogin`), `internal/auth/selfservice.go` (`confirm`, the session verbs), `store/sessions.go`,
`app/apphost.go` (`sys.app.*`, `link.session`, `sessionCall`), `host/gate/apps.go`.
