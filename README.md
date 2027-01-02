# AutoPanel

A lightweight control plane for self-hosted web services, written in Go: a reverse-proxy gate with
automatic TLS certificates, your own services as compose stacks under rootless Podman, and mail
with Stalwart, all run from one terminal panel.

**Status: early, and in daily use on a real server.** It serves sites over HTTPS with certificates
it obtains itself, runs stacks, and sends and receives mail that passes SPF, DKIM and DMARC. Its
interfaces will change before the beta (v0.3.0). [Progress](#progress) lists what is built and what
is next. Decisions are recorded under [docs/decisions](docs/decisions/README.md) as they are made.

## Install

AutoPanel runs on a Linux server with systemd. Point a name's DNS at the server and make sure
ports 80 and 443 reach it. On a server with no firewall on, a first install offers to turn one on,
allowing only SSH and those two ports (`--firewall yes|no` answers it ahead).

**Install or upgrade, in one line:**

```sh
curl -fsSL https://raw.githubusercontent.com/yongjohnlee80/autopanel/main/install.sh | sudo sh
```

**Or read the script before you run it:**

```sh
curl -fsSLO https://raw.githubusercontent.com/yongjohnlee80/autopanel/main/install.sh
less install.sh
sudo sh install.sh
```

A first install asks three things on the terminal:

1. **A contact email** for the Let's Encrypt account that issues the certificates. It is sent only
   to Let's Encrypt.
2. **Staging or production certificates.** Choose staging for the first install on a new server,
   and switch once the site answers: see [Staging and production certificates](#staging-and-production-certificates).
3. **A master passphrase** of at least 12 characters, twice. It is the `root` login for the admin
   TUI and the only way to open the stored secrets without the server's keyfile, so keep it.

The installer downloads the latest release for the machine and checks its SHA-256. When there is
no release to download, it builds from source on the server, which needs git and Go 1.26 or later.
It then creates the `autopanel` system user, installs the binary and two systemd units, and starts
them. Running it again upgrades AutoPanel and keeps the configuration, the store and the keys.

**An upgrade is tried before it is used.** The installer stops AutoPanel, keeps what is installed and
the store, and starts the new version alone to see that it answers. If it does not, everything is put
back and the version before runs again. If the installer is cut off (the power, say), AutoPanel stays
stopped until you run it again, and that run finishes the upgrade or puts it back. Your sites are down
for these seconds, and mail from outside waits; stacks keep running. After an installer that was cut
off, both stay that way until you run it again. A PostgreSQL store needs `pg_dump`, `pg_restore` and
`psql` on the host (the package `postgresql-client`), of the server's version or later; the installer
checks that before it changes anything.

**When a newer release is out,** an administrator sees it in the panel's status bar, and
**System → Update…** shows its version and the line above, to run on the server. AutoPanel never
downloads or installs a release by itself. To know of one, the server asks GitHub once a day for a
small signed file; the request says nothing of the server, and **Update…** turns it off. With mail set
up, it also says whether this AutoPanel has a newer mail server or more memory for it, and opens the
review of that step.

**Upgrading from v0.1.4 or earlier** moves the one `autopanel` service to the two described in
[How it runs](#how-it-runs). The sites are down for the few seconds between the old service
stopping and the new ones starting. If the new services do not start, the installer puts the old
one back and says so. The admin command changes from `sudo -u autopanel autopanel --ui` to
`sudo autopanel --ui`.

**With no terminal** (a provisioning script), give the answers as options. The passphrase file
must be mode 0600, and you can delete it afterwards. Without `--ca`, a no-terminal install uses
staging:

```sh
sudo sh install.sh --email admin@example.com --ca production --passphrase-file /root/autopanel-passphrase
```

| Option | Meaning |
| --- | --- |
| `--email <address>` | the Let's Encrypt contact, instead of being asked |
| `--passphrase-file <path>` | read the master passphrase from a 0600 file |
| `--without-store-checkpoint` | upgrade though a PostgreSQL store cannot be kept; an upgrade that then fails may leave AutoPanel stopped |
| `--version <tag>` | install that release (for example `v0.1.0`) instead of the latest |
| `--source` | build from source on the server instead of downloading |
| `--binary <path>` | install a binary you built yourself |
| `--ca staging\|production` | which Let's Encrypt service issues the certificates, instead of being asked |
| `--http <addr>`, `--https <addr>` | the listeners; `:80` and `:443` by default |
| `--restart always\|on-failure\|no` | the core's restart policy |
| `--no-start` | install without starting the services |

### How it runs

AutoPanel is one binary that runs as two services:

| Service | Runs as | What it does |
| --- | --- | --- |
| `autopanel-gate` | the `autopanel` user, sandboxed | faces the internet on ports 80 and 443; holds only the routes and the certificates it is serving |
| `autopanel-core` | root | holds the store, the keys and the settings; gets the certificates; listens on no network |

The gate asks the core for its routes and certificates over a socket only it can open. If the
gate is ever broken into, the store, the master key and the Cloudflare token are out of its
reach. The core starts the gate, so `systemctl start autopanel-core` starts both. If the core
stops, the gate keeps serving what it has.

The admin TUI and the `--call` command talk to the core, so they run as root.

### Serve your first site

Open the admin TUI on the server:

```sh
sudo autopanel --ui
```

It opens on a sign-in dialog. The user is `root`; type the master passphrase, press Enter, leave
the two-factor code empty until you have enrolled one (below), and press Enter again. Quit or Esc
leaves.

**The main screen** is nine tiled widgets in three rows, which read the server every five seconds:

| Widget | What it shows |
| --- | --- |
| Host | processor use, memory, swap, disk, load and uptime |
| Network | each interface's traffic in and out per second, its totals and its errors |
| Stacks | each stack's containers: state, health and memory |
| Traffic | the requests the gate has served, and each domain with its routes |
| Ports | the sockets listening on the server |
| Certificates | the certificate service in use, and the names it certifies |
| Activity | the newest entries of the audit log |
| Mail | shown once mail is set up: whether mail is ready, what waits to leave, the DNS records not ok |
| Newsletter | hidden at first: what the project says about AutoPanel. Samples for now; nothing is fetched |

Drag a widget with Alt (Option) and the left mouse button to move it in its row or swap it with
another there; drag the border between two with Alt and the right button. The rows keep one height.
The widgets left in a row share its width, and a row with none leaves its height to the others. The icons at the right of the
menu bar are the dock: one per widget and per open panel, dimmed while it is hidden; a click hides
or shows it. **View** does the same by name, hides the status bar, and puts the layout back.

**The menus** open with Alt and the marked letter of their name, or with F10. A button names its
key by its marked letter (`Remove` with its R in the accent colour); **Help → Keys** (F1) lists
every key. `r` reads the screen again and `q` quits.

| Menu | What it holds |
| --- | --- |
| System | **Metrics**, **Audit log**, **Login attempts**, **Open ports**, **Firewall**, **Host checks**; **Theme** and **Language** |
| Routes | **Proxy routes**: the names AutoPanel serves and where each goes; **Domains**: the domains you own |
| Certs | **Certificates**: each name's certificate, when it expires and why its last order failed; **Type**: which Let's Encrypt service issues them, staging or production; **Cloudflare token**: lets AutoPanel write DNS records |
| Services | **Stacks** and **Add a stack**: your services, below |
| Mail | **Set up mail**, **Domains**, **Accounts**, **Server**, **DNS records**: mail with Stalwart, below |
| Users | **Manage users**, **Passphrase**, **Two-factor**, **Two-factor for the admin host**, **API tokens**, below |
| Go | **Terminal**: shells on the server, a tab each |
| View | the widgets, the status bar, and the layout |
| Help | **Keys** and **About** |

**Panels** open over the main screen: the list on the left, the selected row's details on the right,
the buttons under both. Drag a panel with Alt and the left button, resize it with Alt and the right
button; `q` or Esc closes it.

To serve a site, first register the domain it belongs to: **Routes → Domains**, `a`, and its name
(`example.com`). A route's name must be a domain you registered or a name under one; one under none
is refused. Then open **Routes → Proxy routes** and press `a` to add a route: a subdomain (`www`, or
nothing for the domain itself) and the domain, a path prefix (`/`), and the upstream it forwards to
(`http://127.0.0.1:8080`, or one of your stacks' ports, offered in the form). AutoPanel gets the
certificate for a routed name on its first HTTPS request, and redirects plain HTTP to HTTPS.

A domain is removed only when no route would be left under none. Upgrading from v0.2.3 or earlier
registers each name your routes already have as a domain, so nothing stops serving.

### Watch the server

The **System** menu shows the server as it is now. Each panel reads when it opens, and `r` reads
it again.

| Panel | What it shows |
| --- | --- |
| Metrics | the core's uptime and memory; the gate's request counts since it started, its process and its memory, or that it is not reporting; the host's load, memory, and the disk the store is on |
| Audit log | the newest 200 changes made through AutoPanel: who, what, and when |
| Login attempts | logins to the panel, and logins to the server over SSH: accepted, failed, and closed before logging in |
| Open ports | every listening TCP port and bound UDP port, the address it listens on, the process that holds it (named by its executable, with its number) and the user it belongs to, and what it is for when AutoPanel knows: its own listeners, a route's upstream, or, for a socket whose process could not be read, the port's usual service. Each says what the firewall does to a new connection from anywhere: allowed, limited (to whom), blocked, local, or unknown when AutoPanel cannot tell; an allow rule nothing listens behind is a row of its own |
| Firewall | the host's firewall through ufw (a host running firewalld is shown as such, its verdicts unknown, until firewalld is supported): its rules, and whom AutoPanel made each for. Allow a port, revoke a rule, turn it on or off. Turning it on shows first what it would block, and undoes itself after 120 seconds unless you confirm from a new login in a second terminal. A change that would stop new SSH logins from your address is refused, with the commands for doing it by hand if you are sure. An admin's |
| Host checks | the server's posture: a pending reboot, failed units, the firewall off or partial, ports the gate, mail or a stack need that the firewall blocks, Docker and its group, SSH taking passwords, and what to do about each |

**Memory over time.** AutoPanel keeps what each of its parts and each stack's service held in memory,
by the hour, for 30 days. **System → Host checks** says when one was ended for it, was slowed at its
limit, used swap, came near its limit or grows from day to day. **System →
Metrics…, Memory, 30 days…** draws each one's month. Every hour's figures:
`sudo autopanel --call sys.memory.history '{"days": 7}'`.

SSH logins come from the system journal, which the core reads. The gate has no access to it.

### Open a shell

**Go → Terminal** opens a terminal on the server, inside the panel. Choosing it again hides the
terminal; its shells keep running, and the row is checked while it is open.

Each shell is a tab. `+` on the tab strip starts another, and `≡` (or a right click on the strip)
opens the tab's menu: go to a shell, start one, close this one, maximize or hide the terminal. At
the right of the strip, `_` minimizes the terminal, the box maximizes it, and `x` stops every shell
and closes it, asking first while one is running.

The panel runs as root, but a new tab is a login shell of **the user who ran `sudo`**, named on
the tab. Use `sudo` there as you would in any terminal, or choose **New root shell** in the tab's
menu. If you logged in as root itself, every shell is root's.

While a shell has the keyboard, every key goes to its program. The exceptions:

| Key | What it does |
| --- | --- |
| Ctrl+T | leaves the program for the scrollback: move, search (`/`), select (`v`) and copy (`y`) as in vim; `i` goes back to typing |
| F11 | maximizes the terminal, or restores it |
| Ctrl+Tab, Ctrl+Shift+Tab | the next shell, the one before. Many terminals do not send these keys; the tab's menu and the mouse always work |

In the scrollback, `q` or Esc hides the terminal. A shell ends when its program exits, when its
tab is closed, or when the panel quits: nothing started in a tab outlives the panel unless you
detach it yourself (`nohup`, `tmux`).

What is typed in a shell is not in AutoPanel's audit log. The shells are ordinary processes of
the panel, and the daemon neither starts nor sees them.

### Run a stack

AutoPanel runs your services as **stacks**. A stack is a compose file you write: the format
projects already publish. AutoPanel reads it itself and runs its containers under rootless
Podman, as systemd units of an unprivileged user of the stack's own. No compose program and no
Docker is used.

1. Write the stack's definition into a folder of its own, anywhere on the server: a
   `compose.yaml`, a `.env` when the file uses `${VARIABLES}`, and any configuration files the
   containers mount. For example:

   ```sh
   mkdir -p ~/services/site
   cp -r docs/examples/static-site/. ~/services/site/
   ```

2. In the panel (`sudo autopanel --ui`), **Services → Add a stack…** opens a file browser: the
   folders on the left, a preview of the file under the cursor on the right. A folder that holds a
   `compose.yaml` is marked ◆. The preview hides every value of a `.env` file and the value of each
   setting whose name says it is a secret.

3. On the stack's folder, **Import…** asks the stack's name (the folder's own, unless you change it:
   a lower-case letter, then letters, digits and hyphens) and shows a **review** of the folder:
   every file that defines the stack (`compose.yaml`, `.env`, the `env_file`s and the read-only
   mounts, not the data), each container it would run (its image, user, ports, mounts and memory
   limit), and what AutoPanel refuses or warns of. **Nothing is copied yet:** close the review and
   nothing was changed.

4. Confirm. AutoPanel **imports** the folder: it copies what you reviewed into
   `/etc/autopanel/stacks/<name>/`, which only root can change, and remembers the folder it came
   from. Then it makes the stack's user (`ap-<name>`), copies the definition into that user's
   directory (`/var/lib/autopanel-services/<name>`), pulls the images, writes the units and starts
   them. **Prepare only** does all of that but start them, so data can be put in place first.

A definition copied into `/etc/autopanel/stacks/<name>/` by hand works too; it has no source.

**Why a copy:** AutoPanel runs as root. A stack that read your folder on every apply would let
anyone who can write that folder decide what root runs. The copy is root's, and the stack runs on
if the folder is moved or deleted.

**Services → Stacks…** lists each stack, its containers under it, with their state and health;
the details of the selected one are on the right: its image and digest, ports, restarts, when it
started, processor time, memory, and the folder it was imported from. A button acts on the selected
row: a container's row on that service, a stack's row on the whole stack.

| Button | Key | What it does |
| --- | --- | --- |
| Add… | `a` | add a stack from a folder |
| Apply… | `p` or Enter | review the stack's definition as it is now, and apply it |
| Start | `t` | start the service, or the stack |
| Stop | `x` | stop it, after asking; it stays stopped across a reboot |
| Restart | `e` | restart it |
| Logs | `o` | its newest log lines |
| Pull and deploy | `u` | pull its images again, bring up what changed, and take it back if it does not come up |
| Registry | `i` | set or forget the user and the secret its images are pulled from a private registry with |
| Update from source | `s` | review its folder as it is now; confirmed, it is copied over the definition and applied |
| Remove… | `r` | remove the stack, after asking: keep its directory and data, as root's, or delete them |

A stack whose definition changed is marked `*`; one whose source folder changed says so, and
**Update from source** brings the change in.

**A private image** needs its registry's user and secret first: **Registry…**, or, as soon as the
definition is in the stacks' directory, from the command line. The secret comes on stdin, so that it
is on no command line:

```sh
sudo install -m 0600 /dev/null /root/param.json   # then write {"name":"shop","registry":"ghcr.io","user":"bot","secret":"…"} into it
sudo sh -c 'autopanel --call services.registry.set - < /root/param.json'; sudo rm /root/param.json
sudo autopanel --call services.registry.list '{"name":"shop"}'
```

- **Use a token that may only read,** where the registry has them. The stack's own user reads the
  secret while an image is pulled, so whoever takes a stack over can have it too.
- It is given to that stack's pulls alone, and goes when the stack is removed. **For a stack you
  never add, remove it yourself** (`services.registry.remove`): a stack added later under that name
  would have it.

The same from the command line:

```sh
sudo autopanel --call services.browse '{"path":"/home/admin/services"}'          # a folder, for the browser
sudo autopanel --call services.import '{"from":"/home/admin/services/site"}'    # what an import would copy; writes nothing
sudo autopanel --call services.source.check '{"name":"site","from":"/home/admin/services/site"}'   # the review of the folder; changes nothing
sudo autopanel --call services.add '{"name":"site","from":"/home/admin/services/site","accept":"<the review's sha256>"}'   # copies it in, and starts it
sudo autopanel --call services.list                               # each stack and its containers
sudo autopanel --call services.logs '{"name":"site","service":"web"}'
```

Stacks need **Podman 4.9 or newer** on the server. `install.sh` installs it (skip that with
`--no-podman`). Without it the panel and the gate work as before, and a stack is refused with the
reason.

#### Changing a stack

Edit the files in the stack's source folder, then **Update from source** (`s`) in the panel, or
`services.source.check` and `services.apply` with `"source": true`. The folder is reviewed where it is,
and copied over the stack's definition only when you confirm. A definition you keep in
`/etc/autopanel/stacks/<name>/` by hand is edited there and applied with `p`. Nothing changes until
you apply: an apply shows the review again, and then:

- stops and removes the services the file no longer has;
- replaces the stack's configuration with what you reviewed;
- restarts the containers whose unit, image or configuration changed, and no others.

A stack whose definition differs from what is running is marked in the list.

An apply that fails part-way leaves the stack marked incomplete, with the step it stopped at and
why. Apply again to finish it.

#### What an apply reviews, and what it never touches

The review covers every file that defines the stack: `compose.yaml`, `.env`, every `env_file`,
and every file under a mount marked `:ro`. Its hash is what `services.add` and `services.apply`
must be given, so a file edited between the review and the apply is refused, and you are shown
the new review.

A mount **without** `:ro` is the stack's **data**: a database, uploaded files. AutoPanel makes
that folder when it is not there, and never writes into it again. An apply cannot overwrite it,
and a definition that would turn a data folder into configuration is refused. To put data into a
new stack before it first starts, use **Prepare only** in the review (`services.prepare`): it
makes the user, copies the definition and pulls the images, and starts nothing. Copy the data
into `/var/lib/autopanel-services/<name>/stack/`, then add the stack.

A file a container must read as a user that is not the stack's (most images that do not run as
root) has to be readable by all in the definition folder (`chmod 644`). The folder itself is
root's, and the stack's own directory is its user's alone, so no other user of the server reads
it. `.env` is always kept readable by the stack's user only.

#### The compose keys AutoPanel takes

`image`, `command`, `entrypoint`, `environment`, `env_file`, `ports`, `volumes`,
`network_mode: host`, `depends_on`, `restart`, `user` (two numbers, as `"991:991"`), `read_only`,
`cap_add`, `cap_drop`, `tmpfs`, `working_dir`, `hostname`, `mem_limit`, `healthcheck`, and named
`volumes` with no options. `labels` and `container_name` are read and not used: a container is
named `<stack>-<service>`.

Any other key is refused by its name, never dropped: `build`, `privileged`, `devices`,
`networks`, `secrets`, `security_opt`, `sysctls` and the rest. So is:

- a mount from outside the stack's folder (an absolute path, or one with `..`);
- a capability beyond Podman's rootless defaults;
- a host port below 1024: a stack's user cannot bind one, and web traffic goes through a route;
- a port another stack has, or another program listens on;
- a `depends_on` condition other than `service_started`;
- a `${VARIABLE}` that `.env` does not have. The server's own environment is never used.

The review warns, and lets you go on, when: an image is named by a tag and not a digest; a port
is published on every address; a service uses the host's network; a service has no memory limit,
a writable root or no `user`; a value from `.env` is used in a command, where every user of the
server can read it (use `environment` for a secret: it reaches the container through a file).

#### What every stack gets

- Its own unprivileged user, and a directory only that user can open.
- A network of its own: its containers reach each other by service name, and no other stack's
  container is on it. This is not a wall around the stack: a container can still reach what the
  server publishes, another stack's published ports included.
- No way for a container to gain a privilege.
- Each image runs by the digest its pull resolved. A restart or a reboot cannot change the image;
  only a deploy (`u`, `services.deploy`) asks the registry again.
- A service you stop stays stopped across a reboot, with the services that depend on it, until
  you start it.

Each change is written to the audit log **before** it runs, with the review it accepted and how
it ended. If the entry cannot be written, the change is refused and nothing is done. **System →
Audit log** shows them.

#### Removing a stack

**Remove…** (`r`) in the panel, or `services.remove '{"name":"site"}'`, stops the stack and deletes
its units and its user. Its directory, with its data, is kept as root's, under a name no later
stack takes. Choosing to delete the data when the panel asks, or `"purge":true`, deletes the
directory too. The definition folder under
`/etc/autopanel/stacks` is never deleted.

#### Examples

- [`docs/examples/static-site`](docs/examples/static-site): nginx serving a folder of pages on a
  loopback port, for a route to point at.
- [`docs/examples/turn`](docs/examples/turn): a TURN relay ([coturn](https://github.com/coturn/coturn))
  on the host's network. Open its port and its relay range in your firewall. The relay
  authenticates with a shared secret your application makes short-lived credentials from; the
  secret is in a file the relay alone reads, and its other settings are on its command line, so
  a relay that lost its file serves nobody.

#### Coming from v0.2.2

The TURN template and its form are gone, with `services.templates`, `services.deploy`,
`services.update` and `services.secret`. A relay deployed from the template is still listed, and
can only be removed: remove it, then add the example stack above with the same settings.

### Forward a port

A service that is not a website (a game server, a database for one client, SSH to a machine behind
this one) is reached through a port forward: a public TCP or UDP port of this server sent on to a target.
The target is an address and a port, never a host name.

In the panel: **Routes → Port forwarding…** lists the forwards. **Add…** (`a`) takes one line: a
name, the public port or range, the target, then any sources allowed, such as
`game 25565 127.0.0.1:26000`; for UDP write the port as `udp/5353`. It then shows what the forward would be and what adding it does to
the firewall, and adds it when you say yes. **Remove…** (`r`) asks first. To change a forward,
remove it and add it again, or use the command line:

```sh
# what it would be, and the firewall's state for its port; changes nothing
sudo autopanel --call gate.forward.check '{"name":"game","from":25565,"target":"127.0.0.1:26000"}'
# apply it as reviewed: accept is the review's sha256; open makes its firewall rule
sudo autopanel --call gate.forward.add '{"name":"game","from":25565,"target":"127.0.0.1:26000","accept":"<sha256>","open":true}'
sudo autopanel --call gate.forward.list
sudo autopanel --call gate.forward.remove '{"id":1}'
```

- **A stack's port:** publish it on loopback in the stack's definition (`127.0.0.1:26000:25565`)
  and forward to that. The target cannot be the public port itself.
- **A machine behind:** `"target":"10.0.0.5:22"` with a public port of its own, such as 2222, is
  SSH to that machine. Each machine needs its own public port.
- **Only from some addresses:** `"allow":["203.0.113.0/24"]`.
- **A range:** `"from":6000,"to":6009` forwards ten ports, in order, from the target's port.
- **UDP:** `"proto":"udp"`. The service sees this server's address, not the client's. There may be
  256 UDP clients at once over every UDP forward, 16 from one address.
- **A service that reads a PROXY header (TCP only):** `"proxy":true` tells it the client's address; without
  it the service sees the connection as coming from this server.

A forward is refused when it would take SSH's own port or lead to this server's SSH, take a port
something else holds, or lead to a port only AutoPanel may reach. There may be 16 forwards, and
they share 64 connections at once.

From the panel a forward carries no PROXY header and keeps the default limits; `proxy`,
`per_client` and `idle_secs` are set from the command line.

Why it is built this way: [docs/decisions/forwards.md](docs/decisions/forwards.md).

### Reach a machine with no open ports: tunnels

A home server behind a router, or a NAS on a private network, can be served through AutoPanel
without opening a port on it. A small program on that machine, `autopanel-agent`, dials your
server on port 443 and holds a tunnel open. A site or a port forward then reaches a service on
it by name.

**1. Add the agent.** In the panel: **Routes → Tunnels…**, then **Add…** (`a`) and a name for the
machine, such as `nas`. The panel shows an enrolment token once. It works once, for ten minutes.

```sh
sudo autopanel --call gate.tunnel.agent.add '{"name":"nas"}'     # the same, from a shell
```

**2. Install and enrol the machine.** Each release has an
`autopanel-agent-<version>-linux-<arch>.tar.gz` with the agent, its systemd unit and an installer.
On the machine, unpack the one for its architecture, and as root:

```sh
sudo ./install-agent.sh panel.example.com   # paste the token when it waits
```

`panel.example.com` is any name your server already has a certificate for (with its port, as
`panel.example.com:8443`, when your server's HTTPS port is not 443). The installer makes
the user `autopanel-agent`, installs the agent and its unit, makes `/etc/autopanel-agent` (the
agent's alone), enrols, and starts the agent. It prints the key's fingerprint. **Compare it with
the one the panel lists for the agent** before you route anything to it: whoever uses a token
first becomes that agent.

- The token is asked for by the agent itself, on the terminal. It is not an argument, so it stays
  out of the shell's history.
- **To upgrade,** unpack a newer release and run `sudo ./install-agent.sh` with no name: it
  replaces the agent and its unit. It never changes the key or the file.
  - **The agent is left as you had it.** One that ran is restarted on the new version. One you
    had stopped stays stopped, and one you had disabled stays disabled. A masked unit is not
    touched at all.
  - **An upgrade that fails leaves what was there.** The agent and the unit before are kept
    until the new agent is seen running. If it does not start, they are put back and the agent
    that ran is started again: the agent is often the one way in to its machine.
  - **Over a connection that runs through this agent's own tunnel,** your terminal goes away
    when the agent restarts. The script goes on without it, and leaves what it did in the
    journal: `journalctl -t autopanel-agent-install`. If the agent that ran could not be started
    again, that line says so, with the command to start it.
  - A unit you changed to read another file, or to run as another user, is not upgraded by the
    script, whether the agent runs or not: it says so before it changes anything, and you
    install the new agent by hand. A drop-in that changes neither is kept, and the agent is
    upgraded.
- Before it starts or restarts the agent, the installer asks the agent whether it could run
  (`autopanel-agent check`). If the file or the key cannot be used, it stops and says why, and
  an agent that was running is left as it was.
- A token that is refused leaves the agent installed and not enrolled: add the agent in the panel
  again for a new token, and run the installer again.

<details>
<summary>The same by hand</summary>

```sh
install -m 0755 autopanel-agent /usr/local/bin/
install -m 0644 autopanel-agent.service /etc/systemd/system/
useradd --system --no-create-home --shell /usr/sbin/nologin autopanel-agent
install -d -m 0700 -o autopanel-agent -g autopanel-agent /etc/autopanel-agent
sudo -u autopanel-agent autopanel-agent enroll panel.example.com
systemctl enable --now autopanel-agent
```

To take it off a machine: `systemctl disable --now autopanel-agent`, remove
`/usr/local/bin/autopanel-agent`, `/etc/systemd/system/autopanel-agent.service` and
`/etc/autopanel-agent`, then `userdel autopanel-agent`. **Remove** the agent in the panel too.

</details>

**3. Say what can be reached.** The agent's own file, `/etc/autopanel-agent/agent.yaml`, is the
only list:

```yaml
server: panel.example.com
targets:
  photos:  {to: "127.0.0.1:2283"}
  nas-ssh: {to: "10.0.0.5:22"}
  mail-in: {to: "127.0.0.1:2525", proxy: true}   # only for a service that reads a PROXY header
```

```sh
systemctl restart autopanel-agent    # after each change of the file
```

Nothing your server sends can add a target or change where one leads. If the server is ever
broken into, what it can reach on that network is what this file lists, and nothing else.

**4. Use it.** Wherever an address is written, `tunnel://<agent>/<target>` is one:

```sh
sudo autopanel --call gate.route.add '{"host":"photos.example.com","upstream":"tunnel://nas/photos"}'
```

In the panel, give `tunnel://nas/photos` as a route's upstream, or add a port forward with the
line `nas-ssh 2222 tunnel://nas/nas-ssh` to reach that machine's SSH on your server's port 2222.

- A forward through a tunnel is one TCP port. The service learns the client's address only if
  its line in the agent's file says `proxy: true`: each connection to it then begins with a PROXY
  protocol v2 header naming the client, as your server saw it. Say so only for a service that
  reads that header, and not for one that lets clients in by their address: it is taking your
  server's word. Keep that service's port reachable by the agent alone (bound to loopback, or
  let through the firewall from the agent only): whoever else can reach it can send a header of
  their own. A site's route cannot use such a target.
- While the agent is away, a site through it answers `502` and a forward closes the connection.
- A restart does not cut a request short: the agent, and the gate, each let what is in flight
  finish for five seconds before they close the tunnel.
  **System → Checks** says which tunnel is down and what depends on it.
- **Remove** in the panel closes the tunnel at once and forgets the agent's key.
- The panel shows each connected agent's **round trip**: how long the last ping to the agent and
  back took, measured every 15 seconds. `gate.tunnel.agent.list` answers it as `rtt_us`.

The design is in [docs/decisions/forwards.md](docs/decisions/forwards.md#tunnels).

### Run mail

AutoPanel runs [Stalwart](https://stalw.art) as a stack of its own, behind the gate: the gate binds
25, 465, 587 and 993 and forwards each connection to Stalwart with a PROXY header, so Stalwart sees
each client's real address. Every key and setting of mail is sealed under the master key, and DKIM
keys rotate by themselves. The DNS records mail needs are published and kept for you when the
domain's DNS is at Cloudflare; anywhere else, the panel lists them for you to enter.

**[MAIL.md](MAIL.md) is the full guide:** every Mail screen and key, taking over DNS records a
domain already has, setting up a mail app, checking from outside, and troubleshooting. The reasons
behind the design are in [docs/decisions/mail.md](docs/decisions/mail.md).

**Before you start:**

- The host's processor must run Stalwart's build: x86-64-v2 (on a virtual machine, a CPU type of
  `host` or `x86-64-v2`), or arm64. Setting mail up refuses otherwise.
- Port 25 must reach out from the host: many providers block it until asked. And the provider sets
  the host address's reverse name (PTR): point it at the mail host, or receivers will distrust it.
- Decide who writes the DNS records (below): AutoPanel, through a Cloudflare token, or you, by
  hand at your DNS provider.
- The domain is in **Routes → Domains** by its exact name.

#### DNS: what mail needs

An A record that points a domain at the server does not bring it mail: mail goes where the domain's
**MX** record says, and receivers check **SPF**, **DKIM** and **DMARC** before they trust it. So
every mail domain needs these records, whoever writes them. With `example.com` receiving mail on
the mail host `mail.example.com` at `192.0.2.10`:

| Record | Name | Value | Needed |
| --- | --- | --- | --- |
| A | `mail.example.com` | `192.0.2.10` | yes: the mail host's address. Not proxied |
| MX | `example.com` | `10 mail.example.com` | yes: where the domain's mail goes |
| TXT (SPF) | `example.com` | `v=spf1 a:mail.example.com -all` | yes: who may send as the domain |
| TXT (DKIM) | `ap202611e._domainkey.example.com`, `ap202611r._domainkey.example.com` | `v=DKIM1; k=ed25519; …`, `v=DKIM1; k=rsa; …` | yes: the keys mail is signed with. Copy the values from the panel; they change every 90 days |
| TXT (DMARC) | `_dmarc.example.com` | `v=DMARC1; p=quarantine; rua=mailto:postmaster@example.com` | yes: what receivers do with mail that fails |
| TXT (SPF) | `mail.example.com` | `v=spf1 a -all` | recommended: for mail the server sends as itself (bounces) |
| TXT | `_smtp._tls.example.com` | `v=TLSRPTv1; rua=mailto:postmaster@example.com` | optional: TLS failure reports |
| SRV | `_imaps._tcp`, `_submissions._tcp`, `_submission._tcp` (each `.example.com`) | `0 1 993 mail.example.com`, `0 1 465 …`, `0 1 587 …` | optional: lets mail apps find the server by themselves |

**Mail → Domains** lists every one, with its exact value, for each mail domain and, as the last row,
for the mail host itself. `sudo autopanel --call mail.records '{"domain":"example.com"}'` prints the
same.

One record is not in a zone at all: the **reverse name (PTR)** of the server's address, which the
hosting provider sets. Ask it to point the address back at the mail host (`mail.example.com`);
without it many receivers treat the server's mail as spam.

#### With Cloudflare: AutoPanel writes them

When the domain's DNS is hosted at Cloudflare, give AutoPanel an API token, and it publishes every
record above itself, keeps them in step, and rotates the DKIM keys without you:

1. In Cloudflare, **My Profile → API Tokens → Create Token**, from the **Edit zone DNS** template:
   permission *Zone · DNS · Edit*, add *Zone · Zone · Read*, and under *Zone Resources* the zone of
   **every** domain under Routes → Domains, not only the mail domains (see below).
2. Give it to AutoPanel: **Certs → Cloudflare token…**, as an admin, and paste it. It is typed
   unseen, checked with Cloudflare (a mistyped or inactive token is refused and not kept), then
   sealed under the master key. **Certs → Remove Cloudflare token…** forgets it.

   **The token changes how every certificate is obtained:** with it, AutoPanel obtains them all
   through DNS (DNS-01), so a domain whose zone the token does not reach fails at its next renewal.
   If the token cannot be put to use, the one before it is kept.
3. Set mail up (below). The records appear in Cloudflare within the first pass, a minute or two after
   Stalwart is ready; **Sync** runs a pass at once.

AutoPanel writes only the records it needs, and changes or deletes only those it wrote (it keeps
their Cloudflare ids). A record of the same kind that was there before, such as another provider's
MX or an existing DMARC record, is left alone and shown as `different` until you **Take over** it.
The mail host's A record is never proxied: mail does not pass through Cloudflare.

#### Without Cloudflare: you enter them

With the DNS anywhere else (Namecheap, your registrar, your own server), there is no token to give
and AutoPanel cannot write the zone. Mail works the same, but every record shows `manual`, and you
enter each one at your DNS provider:

1. Set mail up (below), and wait for **Mail → Server** to say `ready`.
2. Open **Mail → Domains**. For each domain, and for the mail host's row at the bottom, copy each
   record's name and value from the right side.
3. Enter them at the provider. At **Namecheap**, that is **Domain List → Manage → Advanced DNS**:
   - First, under **Mail Settings**, choose **Custom MX**: the MX records can only be added then.
   - The **Host** field takes the name *without* the domain: `@` for `example.com` itself, `mail`
     for `mail.example.com`, `_dmarc`, `ap202611e._domainkey`, and so on.
   - Paste TXT values as they are, without quotes. The RSA DKIM value is long; paste it whole.
   - An SRV record's fields are split up: Service `_imaps`, Protocol `_tcp`, Priority `0`, Weight
     `1`, Port `993`, Target `mail.example.com`.
   - Leave the TTL automatic.
4. Check what the world sees, for instance `dig +short MX example.com` and
   `dig +short TXT ap202611e._domainkey.example.com`.

The records keep showing `manual`: AutoPanel does not watch a zone it cannot write. What it does
watch is DKIM. A domain signs nothing until its DKIM records answer from public resolvers, and then
switches to signing by itself; **Mail → Domains** shows each key's step move from `published` to
`signing` once you have entered them.

**Every 90 days** a new DKIM pair is made and shows under the domain's records with new names (the
selector carries the month: `ap202702e`). The old pair keeps signing until you enter the new
records; then the new pair takes over, and a week later the old records can be deleted. With the
DNS by hand, look at **Mail → Domains** every few months for new DKIM rows, or move the domain's DNS
to Cloudflare (its free plan is enough), which takes the work away.

#### Setting it up

**Mail → Set up mail** asks the mail host and the first domain, and opens the mail stack's review.
Nothing is written until you confirm it: leave the review, or quit, and Set up mail opens again with
your answers. The review lists mail's four ports (25, 465, 587, 993) with what the firewall does to
each, ticked when they need a rule; where AutoPanel cannot open them it shows the commands that
would, with a Copy button, and a reminder that a provider's firewall in front of the server needs
them too. **Add and start** makes the whole setup at once (the stack's user, its loopback rule,
its files, the stack started, the ticked ports opened, and the record); if a step fails, the ones
before it are undone. **Mail → Server** shows each port, and **Open ports** opens the blocked ones
for a server where they were not opened at set-up.
AutoPanel then sets Stalwart up through its API, by itself, within a minute or two: **Mail → Server**
says `ready` when it is done, and from then on the gate forwards the mail ports.

The mail host's certificate comes from AutoPanel's own certificate service, once the mail host's A
record resolves to this server: **Mail → Server** shows it (`ok until …`), and **Sync** asks for it
again after you have entered the record. A certificate from Let's Encrypt's staging service works
but mail apps warn about it; switch to production (below) once mail runs.

**If AutoPanel loses its way into the mail server** (its API key revoked in Stalwart's own UI, or a
backup restored on one side), mail keeps flowing but nothing can be added, and the host check
`mail-access` says so. **Mail → Server → Repair access…** finds out why without changing anything,
says what it will do, and on your yes does it: a new key made by Stalwart's administrator; or, when
the administrator is lost too, Stalwart's recovery administrator for one restart to give it a new
secret, taken away again whatever happens. No account, domain or message is touched.

**When a new AutoPanel has a newer mail server,** the host check `mail-update` says so, and nothing is
changed by itself. **Mail → Server → Update…** says what it does and how much it copies, and on your
yes mail stops, its data is copied, and the new version is tried on the copy before it is used. If the
trial fails, the version before runs again as it was. See [MAIL.md](MAIL.md#moving-to-a-newer-mail-server).
The same **Update…** gives a mail server of an earlier AutoPanel more memory, which the host check
`mail-memory` tells you of: mail stops for about a minute, and nothing is copied.

#### The panels

**Domains** lists the domains that receive mail; the right side shows each record the selected one
needs and its state:

| State | Means |
| --- | --- |
| ok | the zone holds it as AutoPanel wrote it |
| publishing | just published; resolvers will have it within minutes |
| different | the zone holds a record of that kind AutoPanel did not write (another provider's MX, a DMARC record already there). Nothing is published beside it: **Take over** replaces it after showing it (an SPF record is merged instead) |
| manual | no Cloudflare token: enter the value at your DNS provider yourself (above) |
| failed | Cloudflare refused it; the error says why |

A domain's DKIM keys are listed under its records: a new pair is published, then signs once public
resolvers answer its records; every 90 days the next pair takes over.

**Accounts** makes mailboxes (`name@domain`, 5 GB by default) and deletes them. Mail apps sign
in with **app passwords**, one per device:

1. Select the mailbox and press **New app password…** (`n`), and name the device ("Ana's phone").
2. The dialog shows the password once: as one line to type or paste, in groups of four to check
   it, and as a QR code a phone's camera can read. Beside it are the settings: the user name (the
   full address), IMAP on 993 (SSL/TLS), SMTP on 465 (SSL/TLS) or 587 (STARTTLS).
   **Copy password** (`p`) puts it on the clipboard of the computer you use the panel from (the
   terminal does the copy, so it works over SSH), and closing the dialog empties the clipboard.
3. Set the device up, and once it signs in press **Done**. An app password not kept within ten
   minutes stops working; **Cancel** revokes it at once.

Stalwart generates each app password (`app_` and 36 random letters and digits); AutoPanel refuses
one weaker than 128 bits and keeps none. **Revoke** (`v`) stops one device without touching the
others. App passwords do not expire on their own.

A mailbox's own password is generated by AutoPanel, sent to Stalwart as a hash, and told to no
one, so only app passwords sign in. Mailboxes made before v0.2.9 keep the password they were given
until **Lock password…** (`o`) replaces it the same way; set their devices up with app passwords
first.

**User…** (`u`) says whose a mailbox is: type the name of a user of AutoPanel to join the mailbox
to that user, or an empty line to end the join. One mailbox a user, and one user a mailbox; to
give a mailbox to another user, end its join first. A joined mailbox, a user who has one, and mail
itself are not removed until the join is ended. A mailbox removed in the mail server itself
while it was joined leaves its join as a row of its own, marked **join only**, after the
mailboxes; so do all joins while the mail server does not answer. Only **User…** applies to such
a row, to end the join. The user then reads and writes its mail in a browser, at `/mail` on the
[application host](#signing-in-from-a-browser-the-application-hosts). Whose a mailbox is, is shown to administrators and operators; the
mail role sees that it is joined.

**Aliases…** (`i`) gives a mailbox more addresses, **Forward…** (`w`) sends its mail on to an
address outside mail's domains, and **Disable** (`d`) stops its sign-ins until it is enabled again.

**Mail in a browser** is AutoPanel's own page. A stranger's message runs nothing and fetches nothing in it.
[MAIL.md](MAIL.md#mail-in-a-browser) has how to turn it on, its limits, and who can read what.

### Users, two-factor and API tokens

Root is the first admin. Under **Users** you can give other people their own login, turn on a
second factor, and make tokens for scripts.

**Roles.** Every user has one:

| Role | May |
| --- | --- |
| admin | everything, including users, the gate's settings and setting mail up; holds the master key |
| operator | run routes, stacks and mail, read their logs and the host's files; not users, certificates' settings or the gate's settings |
| mail | manage mail domains and accounts; read routes, domains and the server's status; not stacks or certificates |
| viewer | read what the screen shows, change nothing; never logs, files or who logged in |
| member | nothing of the server: their own account, their own drive, and the mailbox joined to them |

Everyone may change their own passphrase, two-factor and tokens. Menus a role cannot use are greyed
out, and the daemon refuses them regardless. Only admins hold a copy of the master key. The
server's keyfile opens the vault when the core starts; without it (removed, or a store restored on
another server), only an admin's login unlocks the vault, and until then the sign-in dialog says the
vault is locked and users with two-factor cannot sign in yet.

**Users → Manage users…** (admins) lists everyone with role, two-factor and state. **Add** asks a
name, a role (viewer unless you change it) and a first passphrase; **Reset** sets a new passphrase;
**Role** changes the role (with a new passphrase, since an admin's login holds the key and anyone
else's does not). In every case the user must choose their own passphrase at their next login, and
can do nothing else first. **Disable**, **Unlock** (after ten failed logins an account is locked for
15 minutes) and **Remove** do what they say. Root and the last admin cannot be demoted, disabled or
removed. A passphrase is at least 12 characters, does not contain the user's name, and is not one
of the 10,000 most common passwords.

**Users → Two-factor…** shows a secret and an `otpauth://` link for any authenticator app (Aegis,
Google Authenticator, 1Password and the like), then asks a code from it, then shows ten recovery
codes once: each signs you in once in place of a code if you lose the app. From then on, type the
code in the sign-in dialog's second field. Turning it on or off asks for your passphrase again, and
turning it off takes a code. If someone loses both their phone and their codes, an admin turns it off
for them (the admin's passphrase is asked again):

```sh
sudo autopanel --call auth.totp.disable '{"name": "ana"}'
```

An administrator or an operator turns two-factor on here or with `autopanel --call`, never from a browser,
because the admin application's host takes only a two-factor of this kind. If yours was turned on from a
browser, or by a version before this one, type one code under **Users → Two-factor for the admin host…**,
or:

```sh
sudo autopanel --call auth.totp.attest   # asks for the next code, after the login's
```

**Users → API tokens…** makes a token for a script: a name, a role (viewer unless you ask for
more, and never above your own) and how many days it lasts (90 by default, 365 at most), then your
passphrase again. It is shown once; put it in a file only root can read and pass the file:

```sh
sudo install -m 0600 /dev/null /root/backup.token   # then paste the token into it
sudo autopanel --call --token-file /root/backup.token services.list
```

The file must be root's and mode 0600, or it is refused; a token is never read from the command line
or the environment. A token never manages users, tokens or passphrases, follows its owner (a
demoted owner's tokens are demoted, a removed owner's stop), and is named on the audit log as
`token <name> of <user>`. **Revoke** ends one at once.

A token of the role `deployer` names one stack. It may deploy that stack and read how the deploy
ended, and nothing else. It is for a build server, and it goes when the stack is removed.

**Sessions.** The panel asks for the login again after 30 minutes without a key, and the daemon
ends any login after 12 hours. An upgrade starts the daemon again and ends every login: an open
panel says so, waits for the daemon and asks for the login again.

### Signing in from a browser: the application hosts

The browser applications are served on host names of their own, off until you name them: the
drive (below) and [mail](MAIL.md#mail-in-a-browser) on one, and the admin application on another. Each signs
you in on its first page.

The name's domain is registered first, as for a site (**Routes → Domains**, or the first line here),
and its DNS points at this host; the certificate is obtained the same way.

```sh
sudo autopanel --call gate.domain.add '{"name": "example.com"}'
sudo autopanel --call sys.app.set '{"host": "web.example.com"}'
# the admin application only from addresses you name: with none, from nowhere
sudo autopanel --call sys.app.set '{"host": "web.example.com", "admin_host": "admin.example.com", "admin_allow": ["203.0.113.0/24"]}'
sudo autopanel --call sys.app.get
```

A set without `admin_host` turns the admin host off, so name every host you want to keep.

Signing in on the admin host takes an administrator or an operator with two-factor that was turned on, or
vouched for, on this server itself ([above](#users-two-factor-and-api-tokens)). Without it the answer
is that of a wrong passphrase; the audit log says why. Its pages show what needs you, the routes and their
certificates, the stacks, mail, the users and the audit log. A mailbox's daily changes are made there too: a
new mailbox, its other addresses, forwarding, whose it is, its app passwords, and disabling it. A new app
password, a forwarding and giving a mailbox to a user ask for a new code from your authenticator, which then
stands for 15 minutes.
Everything else is changed in the panel.

A browser sign-in never opens the vault, is limited to 5 a minute from an address, and counts its
failures apart from the console's, so nobody on the internet can lock you out at the host.
`auth.session.list` shows your browser sessions and `auth.session.end` ends any of them.

### Run a drive

Members can keep files on your server's name, send and save them in a browser, and share a folder or
a file with each other. The files' contents are in a bucket of yours at any S3-compatible provider,
encrypted on this host before they leave it; their names, folders and shares are in AutoPanel's
store. The drive is off until you give it a bucket and turn it on.

**You need:**

- an application host (above): the drive is at `/drive` on it;
- an empty bucket for the drive alone, **with versioning off**: a bucket that keeps old versions of what
  is removed is refused;
- a key that may read, write, list and delete in that bucket, and no more.

Put the settings into a file only root can read, and give it to the call, so that the secret is on
no command line:

```sh
sudo install -m 0600 /dev/null /root/bucket.json
sudoedit /root/bucket.json
# {"endpoint": "https://s3.example.com", "region": "eu-1", "bucket": "my-drive",
#  "key_id": "...", "secret": "..."}
sudo sh -c 'autopanel --call drive.bucket.set - < /root/bucket.json' && sudo rm /root/bucket.json
sudo autopanel --call drive.set '{"on": true}'
```

The bucket is tried before it is kept: one small object is written, read and removed. Add
`"path_style": true` if your provider wants the bucket's name in the path. Once the drive holds
files, only the key can be changed; another bucket needs an empty drive.

**Members.** Everyone with a login has a drive of 5 GiB, whatever their role. See how full each one is (a
member is listed once they have used it), and give one more:

```sh
sudo autopanel --call drive.usage
sudo autopanel --call drive.quota.set '{"name": "ana", "allowed": 53687091200}'   # 50 GiB, in bytes
```

In the panel this is **Users › Drives…**, with each member's devices and how the bucket's clean-up stands.

No verb shows an administrator a member's file, or its name. A member whose drive holds anything can't be
removed from the users: `drive.remove '{"name": "ana"}'` removes the drive first, for good.

**What a member can do** at `https://web.example.com/drive`:

- **Send files** with the button, or by dropping them on the page: up to 5 GiB each, two at a time.
  When a name is taken, the page asks: replace that file, keep both, or skip. Whole folders can't be
  sent yet.
- **Share** a folder or a file with another member by their login name, to read or to change. What a
  share holds is its owner's: it counts in the owner's drive, and only the owner can remove it.
- **Undo.** What is removed is in the trash for 30 days. What a replaced file held before can be
  brought back by its owner, for up to 30 days: a file keeps its latest hundred. Both count in the
  drive's size until then; deleting from the trash is for good.

**Open the drive in a computer's or a phone's own file app** (WebDAV). It is off until you give devices a host
name of their own, whose DNS record points at this server like the application host's. The call sets
all of the application hosts, so name yours again:

```sh
sudo autopanel --call sys.app.set '{"host": "web.example.com", "dav_host": "files.example.com"}'
```

Then each member has a tab **Devices** in their drive. **Add a device** asks for its name, what it may open and
do, and the member's passphrase, and shows an address, a user name and a secret for that device
alone, once. **Remove** ends a lost phone or laptop at once; `drive.member.devices` and
`drive.member.device.revoke` do it for a member who can't.

- **What a device removes or saves over** goes where the page puts it: to the trash, or to the earlier versions.
- **Tried with** GNOME's file tools, rclone, davfs2 and cadaver. A Mac's Finder, the Windows Explorer and a phone's apps have
  not been tried yet. Files are not locked while a program has them open, so some programs may open them to
  read only.
- **A copy within the drive** is made by the device: it reads the file and sends it again.

**Back up AutoPanel's store, not only the bucket,** and keep the master passphrase or the server's
keyfile. The keys of the files are in the store, sealed by the vault: without them nobody can read
what is in the bucket, you included.

`drive.sweep.get` says how the bucket's clean-up stands. `drive.set '{"on": false}'` turns the drive
off for everyone and removes nothing.

**Not yet:** a link for someone who has no login, showing a
file in the browser.

### Back up

Each stack's data and AutoPanel's own state are copied to one place off the host, encrypted before they
leave it. The place is a bucket (S3), or a folder on another disk, which does not help when the host is lost.

```sh
sudo autopanel --backups set                                   # names the place, and shows the recovery key once
sudo autopanel --call backup.run                               # makes a copy of everything now
sudo autopanel --call backup.run '{"stack":"shop"}'            # or of one stack
sudo autopanel --call backup.status                            # where they go, and how the last ten went
```

- **Keep the recovery key somewhere else than on this host.** When the host is lost, nothing else opens the
  copies. `backup.recovery.new` makes another, and the one before then opens nothing.
- **A stack is stopped for its copy,** for as long as it takes to read the files that changed since a first
  copy, which is made while it runs. After 30 minutes the copy is given up and the stack started.
- **Not copied:** the drive's files, which are in their own bucket, and images.
- **Every night at 03:30,** by the server's clock; 7 days', 4 weeks' and 6 months' last copies stay. Change it
  with `backup.set '{"at":"04:15","keep":{"daily":14,"weekly":8,"monthly":12}}'`. A night on which the server
  was off waits for the next.
- **Once a week** a part of the copies is read back, and the copy of AutoPanel's store opened. **Host checks
  say** when a backup failed, is late, cannot be read, or a stopped service did not come back. They are read,
  and nothing is sent: somebody has to look.
- **Put a stack back** in two steps, a review and its `accept`:

  ```sh
  sudo autopanel --call backup.list '{"stack":"shop"}'                                       # the copies there are
  sudo autopanel --call backup.restore.check '{"stack":"shop","snapshot":"<snapshot>"}'      # what it would do
  sudo autopanel --call backup.restore.apply '{"stack":"shop","snapshot":"<snapshot>","accept":"<sha256>"}'
  ```

  The stack's data is replaced, and its definition stays as it is now. What was replaced is kept until
  `backup.kept.remove '{"stack":"shop","restore":"<id>"}'`; if the stack doesn't come up on the copy, it gets its
  own data back.
- **Not there yet:** a whole host put back by the installer. Until then it is done by hand, with restic itself
  and the recovery key.
- **A host that cannot reach GitHub** is given restic as a file: download the one
  [published](https://github.com/restic/restic/releases/tag/v0.20.0) for its kind of machine (`.bz2`), then
  `sudo autopanel --backups set --restic <file>`.

Why it is built this way: [docs/decisions/backups.md](docs/decisions/backups.md).

### Calling AutoPanel from another machine: the HTTPS API

A script elsewhere (a monitor, a CI job) calls AutoPanel over HTTPS with an API token. The API is
off until you give it a host name of its own, under a domain you have registered. In the panel:
**System → HTTPS API…** takes the host on one line, followed by any source ranges that may call it;
an empty line turns the API off. Or from the command line:

```sh
sudo autopanel --call sys.api.set '{"host": "api.example.com"}'
# or only from addresses you name:
sudo autopanel --call sys.api.set '{"host": "api.example.com", "allow": ["203.0.113.0/24"]}'
sudo autopanel --call sys.api.get
sudo autopanel --call sys.api.set '{"host": ""}'      # off again
```

Point the name's DNS at this host, as for a site; its certificate is obtained the same way and is
on **Certs → Certificates**. Then, from anywhere:

```sh
curl -s https://api.example.com/v1/health
curl -s -X POST https://api.example.com/v1/call/gate.route.list -H "Authorization: Bearer $TOKEN"
curl -s https://api.example.com/v1/contracts -H "Authorization: Bearer $TOKEN"   # what this token may call
```

- A call is `POST /v1/call/<verb>` with the verb's parameter as a JSON body: the same verbs,
  results and errors as `autopanel --call`.
- Only verbs marked public are served. Today those are reads (the status, the host checks, routes,
  domains, certificates, stacks, and with an admin's token the firewall) and one that changes
  something: the deploy of a stack.
- A token made with the viewer role reaches all of the reads but the firewall and the deploys.
- Limits: 60 requests a minute from one address, 8 calls at once, a 64 KiB body.
- A refused call is on **System → Audit log**, with the token, its owner and the address. A read
  that succeeds is not: a monitor that polls leaves the log alone.

Why it is built this way: [docs/decisions/api.md](docs/decisions/api.md).

#### Deploy a stack from a build

Make a token of the role `deployer` for the stack (**Users → API tokens…**) and keep it as a secret
of the build server. A build's last step, once it has pushed the image:

```sh
api=https://api.example.com/v1/call
ask() {
  curl -fsS -X POST "$api/$1" -H "Authorization: Bearer $DEPLOY_TOKEN" \
    -H "Content-Type: application/json" -d "$2"
}

started=$(ask services.deploy '{"name":"shop"}') || exit 1     # refused: nothing was deployed
id=$(printf %s "$started" | jq -er .id) || exit 1
outcome=running
for _ in $(seq 120); do                      # ten minutes at most
  sleep 5
  last=$(ask services.deploy.get "{\"name\":\"shop\",\"id\":\"$id\"}") || continue
  outcome=$(printf %s "$last" | jq -r .outcome)
  [ "$outcome" = running ] || break
done
printf '%s\n' "$last" | jq .
[ "$outcome" = stayed ]                      # or unchanged with no why: the tag had not moved
```

- **The image's tag stays the same:** the stack's definition names `shop:live`, say, and the build
  moves that tag. A deploy never changes the definition.
- **An image that does not come up is taken back,** and `why` says what was seen. Up means running
  for 15 seconds without a restart, and healthy when the image or the definition has a health check.
- **`unchanged` with a `why`** is a deploy that could not begin, such as an image that could not be
  pulled.

### Publish a site

AutoPanel builds a site's pages from the documents published to it: Markdown (`md`), Markdown
with files of its own (`xmd`), or HTML. A site is a host name. Each document has one of four
levels, and is private unless you say otherwise.

| Level | Who reads it | Where |
| --- | --- | --- |
| `public` | anyone | `https://<site>/<address>/` |
| `protected` | whoever gives its passphrase | the same address, after the passphrase |
| `internal` | every member, signed in | `/s/<site>/<address>/` on the application host |
| `private` | its owner, and the members it is shared with | the same |

In the panel:

- **Sites → Sites** lists the sites and where each one's builds are. *Add* makes one, *Content
  host* names the host that serves HTML documents which run their scripts, and *Remove* deletes a
  site with its documents. It is an administrator's.
- **Sites → Themes** keeps your own themes: folders of this host with layouts for a site's pages (see
  "A theme of your own"). *Add* takes one from its folder, and replaces one of the same name; the sites
  that use it are built again. *Theme* in Sites → Sites chooses a site's. An administrator's.
- **Sites → Documents** shows a site's folders and documents, a folder at a time, each with its
  level and its owner. *Level*, *Share*, *Passphrase*, *No passphrase* and *Remove* act on the
  selected one. A document's text is published, never typed in the panel.

From the command line:

```sh
sudo autopanel --call site.add '{"host": "blog.example.com"}'
sudo autopanel --call site.doc.put '{"site": "blog.example.com", "slug": "hello", "format": "md", "visibility": "public", "body": "# Hello\n\nA first page.\n"}'
# where its builds are: the page is live once live_build reaches the build the publish answered
sudo autopanel --call site.status '{"host": "blog.example.com"}'
# change its level; what was published is kept
sudo autopanel --call site.doc.set '{"site": "blog.example.com", "slug": "hello", "visibility": "internal"}'
# a folder, and what is in the site's root
sudo autopanel --call site.folder.add '{"site": "blog.example.com", "path": "offers", "visibility": "protected"}'
sudo autopanel --call site.node.list '{"site": "blog.example.com"}'
```

- **Point the site's DNS at this host,** as for a route; its certificate is obtained the same way.
- **A change is the owner's.** Only a document's owner changes its text, its level or its share
  list. An administrator may read every document (the read is in the audit log), set a
  passphrase and remove a document.
- **Set a passphrase in the panel** (*Passphrase…*): on the command line it would stay in the
  shell's history. A protected folder or document lets nobody in until it has one.
- **Members read internal and private documents on the application host,** which is off until
  you name it (see "Signing in from a browser").
- **A build that fails leaves the pages as they were,** and `site.status` gives its reason.
- **Diagrams and charts:** a `mermaid` block is drawn in the reader's browser by a script the
  binary carries; a Vega-Lite chart is drawn when the page is built.
- **Limits:** a document's text 512 KiB, a diagram's source 64 KiB, 64 files a document, an image
  1.4 MiB. `autopanel --call` takes a document as one argument, which the system holds to
  128 KiB.

**Search.** A site with a public document has a search page, linked in its header. It looks through the public
documents in the reader's browser: the words typed are sent to nobody, and nothing of a protected,
internal or private document is in what it reads. A site's largest index is 4 MiB; past that the newest
documents are searched.

**Links.** Under a public document are the documents it links to and those that link to it, with a small picture of
both. Only public documents are listed or drawn. A link that you write in a public document to one that is not
public stays on the page as you wrote it.

**A theme of your own** is a folder on the host, with one or more of the four layouts:

```text
mine/
  layouts/Article.astro    a document's page
  layouts/List.astro       a folder's page
  layouts/Home.astro       the home page
  layouts/Search.astro     the search page
  components/              its own .astro, .ts and .json files
  styles/                  its own .css files
  assets/                  images and fonts, served at /_theme/<name>
```

A page without a layout of yours is the kit's. The layouts are [Astro](https://docs.astro.build)
components; they import `kit:input` (the documents and the configuration), `kit:Head` (a page's head)
and `kit:Base` (the kit's whole frame).

`autopanel --site-theme-new mine` writes such a folder with AutoPanel's own layouts to start from, and a
`README.md` that says what they can use.

```sh
sudo autopanel --call site.theme.put '{"name": "mine", "from": "/home/ana/mine"}'
sudo autopanel --call site.set '{"host": "blog.example.com", "theme": "mine"}'
```

- **A theme is code.** It runs while the site is built, in a container with no network that holds the
  public documents alone. A page with a script, a form or something from another host is refused, and the
  pages that are served stay as they were; `site.status` says why, with the file and line where there is one.
- **Protected, internal and private documents keep the kit's look.**
- **At most** 500 files, 5 MiB in all and 1 MiB a file; no links, and no other folders. One layout at least.

Why it is built this way: [docs/decisions/site.md](docs/decisions/site.md).

### Themes and languages

**System → Theme** offers ten themes, and **System → Language** six languages: English, Korean,
Japanese, Simplified Chinese, Spanish and Brazilian Portuguese. Both take effect at once and are
kept in AutoPanel's store, so the panel opens the same way next time.

### Certificates and their renewal

**Certs → Certificates** lists every name AutoPanel serves, and the mail host, with the certificate
it holds for each:

| State | Means |
| --- | --- |
| none yet | no certificate yet: the first HTTPS request for the name orders one |
| valid | nothing to do |
| renewing | in the last third of its life: the next request for the name renews it |
| expired | the next request must obtain a new one first; until that works, browsers refuse the site |
| unknown | the stored certificate could not be read; with the vault locked, log in first |

The right side shows who issued the selected certificate, when it expires, when its renewal
starts, and, if the last order for the name failed, when and why. Opening the panel orders
nothing. `sudo autopanel --call certs.list` prints the same.

A certificate is renewed when a request for its name arrives in the last 30 days of its 90. A name
nobody asks for is not renewed, and gets a new certificate at its next request.

Every order is in the audit log (**System → Audit log**) as `certs.obtained`, `certs.renewed` or
`certs.failed`. **System → Host checks** raises an alert when a certificate has expired or is
within 7 days of its end, and a notice when a name's last order failed. See
[docs/decisions/certs.md](docs/decisions/certs.md).

### Staging and production certificates

Let's Encrypt runs two services, and the installer asks which one to use:

| | Staging | Production |
| --- | --- | --- |
| Certificates | test certificates | real certificates |
| Trusted by browsers | **no**: a browser shows a certificate error | yes |
| Limits | loose: a mistake costs nothing | strict: a name that keeps failing its check is refused for an hour or more, and the same certificate is issued only a few times a week |
| Use it | first, on a new server or a new name | once the site answers on staging |

Both check the name the same way, so a certificate from staging proves that DNS points at the
server, that ports 80 and 443 are reachable, and that AutoPanel can answer the challenge. That is
why staging comes first: a wrong DNS record or a closed port fails there for free, where it would
use up the production limits.

**Check a staging site** with a client that skips verification:

```sh
curl -kI https://example.com
```

The certificate's issuer then starts with `(STAGING)`. A browser will refuse the page, and for a
name under a domain that browsers force to HTTPS (`.app`, `.dev`), it offers no way past the error.

**Switch to production** when the site answers: in the panel, open **Certs → Type** and choose
**Production**. It takes effect at once, with no restart, and AutoPanel gets the real certificate
on the next HTTPS request for each routed name. The same menu switches back to staging.

The menu marks the service in use, and the panel's overview names it. From a script:

```sh
sudo autopanel --call certs.ca.set '{"ca":"production"}'
sudo autopanel --call sys.status
```

The installer's choice (`AUTOPANEL_ACME_CA` in `/etc/autopanel/autopanel.env`) is what a new
install starts with. A choice made in the panel or with `certs.ca.set` is kept in AutoPanel's store
and replaces it from then on.

If you know the server is set up correctly, install with production from the start: answer `2` at
the prompt, or pass `--ca production`.

### Check and remove

```sh
systemctl status autopanel-core autopanel-gate
journalctl -u autopanel-core -u autopanel-gate -e
sudo autopanel-uninstall --check     # lists what a removal would take; changes nothing
sudo autopanel-uninstall --apply     # removes the services and the binary; keeps data, config and keys
sudo autopanel-uninstall --purge     # removes everything, after backing the store up
```

A deployed service is stopped by `--apply`, and its user and directory are deleted by `--purge`.
`--keep-services` leaves the deployed services running, with their users and directories.

## Progress

**Built:**

| Area | What works |
| --- | --- |
| Proxy gate | routes by host and path, changed without a restart; a request in flight finishes on the route it started with. HTTP/2, WebSocket upgrades, streamed answers and large uploads pass through. Behind Cloudflare, the client's address is believed only from Cloudflare's ranges |
| Certificates | Let's Encrypt, staging or production, by HTTP-01 and TLS-ALPN-01, or by DNS-01 with a Cloudflare token. Kept in the store. A name no route holds gets no certificate. Each name's certificate, its end and its last failed order are in the panel; every order is in the audit log |
| Two processes | a sandboxed gate that faces the network, and a core that listens on no network and holds the store and the keys. The gate keeps serving while the core restarts |
| Store | SQLite by default, PostgreSQL as an option; migrations for both, tested on both |
| Users | four roles, two-factor codes with recovery codes, lockout after failed logins, API tokens for scripts |
| Port forwards | a public TCP or UDP port, or a small range, sent on to a stack's port or a machine behind: reviewed before it is applied, with a firewall rule of its own. Never SSH's own port |
| Tunnels | a machine with no open port dials the server and holds a tunnel; a site or a TCP forward reaches a service on it by name. The machine's own file is the only list of what can be reached |
| HTTPS API | JSON over HTTPS for scripts elsewhere, with an API token, on a host of its own: reads of the status, checks, routes, domains, certificates, stacks and the firewall. Off until its host is set |
| Stacks | a compose file, reviewed before it runs, under rootless Podman as a user of its own |
| Site | a host's pages built from published documents (Markdown, Markdown with its files, or HTML) in a container with no network, and checked before they are served. Four levels: public, protected by a passphrase, members only, or private with a share list. Mermaid diagrams and Vega-Lite charts |
| Mail | Stalwart behind the gate; DNS records published and kept through Cloudflare, or listed to enter by hand; DKIM keys rotated; app passwords per device; a page to read and write mail in a browser. See [MAIL.md](MAIL.md) |
| Drive | members' files in a browser: folders, sending, sharing, a trash and earlier versions. Contents encrypted on the host, in an S3-compatible bucket |
| Firewall | the server's own firewall through `ufw`: its rules and who made each, every open port's verdict, a guard against locking yourself out of SSH, an enable that undoes itself unless a new login confirms it, ports opened for mail and for stacks and closed with them |
| Monitoring | metrics, the audit log, login attempts, open ports and who holds them, and host checks: the server's posture as findings |
| Panel | a terminal UI over SSH: menus, movable panels, a dashboard, shells in tabs, themes, six languages |
| Install | one line, from a release with its checksum verified; an upgrade that does not start is put back; an uninstall script |

**In progress:**

1. `firewalld` beside `ufw`, for hosts that use it.

**Next:**

1. Publishing to a site straight from AutoDoc, and over the HTTPS API with a token.
2. The admin pages as a browser application.
3. Health checks per upstream.

## Design principles

- **The core holds the business rules; adapters reach the outside world.** The operating system,
  network, store and clock are reached through interfaces, so the rules never depend on them.
- **Nothing is public by default.** The panel's control plane is private, and every call reachable
  from the internet is declared explicitly.
- **Built on [golib](https://github.com/yongjohnlee80/golib):** shared building blocks come from
  golib, which grows when AutoPanel needs something it lacks.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
