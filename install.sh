#!/usr/bin/env sh
#
# AutoPanel installer. Run as root on the server.
#
#   sudo ./install.sh                                        # first install: asks for the contact email, staging or
#                                                            # production certificates, and the master passphrase
#   sudo ./install.sh --email admin@example.com              # the same, with the email given
#   sudo ./install.sh                                        # upgrade: replaces the binary and the units, keeps everything else
#
# Where the binary comes from, in this order:
#   a. --binary <path>, or an unpacked release (make dist) with autopanel,
#      uninstall.sh and the two unit files beside this script;
#   b. the release tarball for this machine from GitHub: the latest release, or
#      the one --version names. Its published SHA-256 is checked, and a
#      mismatch stops the install;
#   c. when no release can be downloaded, a build from source on this host
#      (git and Go 1.26 or later): the tag, or main when there is no release yet.
#      --source goes straight here.
# All of that happens in a temporary directory, before anything on the host is
# changed.
#
# AutoPanel runs as two services. The gate (autopanel-gate.service, user
# "autopanel") faces the internet and holds nothing but the routes and the
# certificates it is serving. The core (autopanel-core.service, root) holds
# the store, the keys and the settings, listens on no network, and starts the
# gate.
#
# What it does, in order:
#   1. creates the system user "autopanel" (no login shell, no home), for the gate;
#   2. installs /usr/local/bin/autopanel, the systemd units and this release's
#      uninstaller, /usr/local/sbin/autopanel-uninstall (an upgrade does it in 5);
#   3. creates /etc/autopanel (root's, 0700) with autopanel.env,
#      /etc/autopanel/keyslot for the service keyfile, and /etc/autopanel/stacks,
#      where each stack's compose file goes; installs Podman (4.9 or newer),
#      which runs the stacks, unless --no-podman says not to;
#   4. on first install, asks twice for the master passphrase and runs
#      `autopanel --init`, which makes the root user, the master key and the
#      keyfile that lets the core unlock it after a reboot;
#   5. enables and starts the core, which starts the gate.
#
# An upgrade is tried first. AutoPanel stops, what is installed and the store
# are kept, and the new core is asked which version it is before it is used.
# When it does not answer, everything is put back and what ran is started
# again. A run that is cut short is taken up by the next one.
#
# An install from before the two services (one autopanel.service) is moved
# over in step 5: the old service keeps serving until the new ones are
# installed, and is put back if they do not start.
#
# The master passphrase is root's login for the admin TUI and the only way to
# open the store's secrets without the keyfile. It is read from the terminal
# with echo off, passed to --init on stdin, and never written anywhere.
# Losing both it and the keyfile loses every sealed secret.

set -eu

PREFIX_BIN=/usr/local/bin
UNINSTALLER=/usr/local/sbin/autopanel-uninstall
UNIT_DIR=/etc/systemd/system
CORE_UNIT=$UNIT_DIR/autopanel-core.service
GATE_UNIT=$UNIT_DIR/autopanel-gate.service
SITE_UNIT=$UNIT_DIR/autopanel-site.service   # the sites' serving process: the core starts it while a site exists
SITE_USER=autopanel-site
DRIVE_UNIT=$UNIT_DIR/autopanel-drive.service # the drive's process: the core starts it while the drive is on
DRIVE_USER=autopanel-drive
MAIL_UNIT=$UNIT_DIR/autopanel-mail.service   # the mail page's process: the core starts it once mail and an application host are set
MAIL_USER=autopanel-mail
SITE_DIR=/var/lib/autopanel-site
SHARE_DIR=/usr/local/share/autopanel
APPS_DIR=$SHARE_DIR/apps                     # the browser applications' files, the release's own
OLD_UNIT=$UNIT_DIR/autopanel.service   # the one service of v0.1.4 and earlier
CONTROL_SOCK=/run/autopanel-core/control.sock
CONF_DIR=/etc/autopanel
ENV_FILE=$CONF_DIR/autopanel.env
KEY_DIR=$CONF_DIR/keyslot
STACKS_DIR=$CONF_DIR/stacks   # one folder per stack's definition
KEYFILE=$KEY_DIR/service.key
STATE_DIR=/var/lib/autopanel
DROPIN=$UNIT_DIR/autopanel-core.service.d/restart.conf
RUN_UNITS=/run/systemd/system
JOURNAL=$STATE_DIR/upgrade.journal     # the step an upgrade has reached
FENCE=$STATE_DIR/upgrade.fence         # while it is there no unit of AutoPanel starts
KEPT=$STATE_DIR/previous               # what an upgrade replaces, until it has ended
TOOL_KEPT=$PREFIX_BIN/autopanel.upgrade # the new binary, for the installer's own questions
SVC_USER=autopanel

REPO=yongjohnlee80/autopanel
MIN_GO_MAJOR=1
MIN_GO_MINOR=26

HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
BINARY=""         # --binary; otherwise found beside this script, downloaded or built
FILES=""          # the directory holding autopanel.service and uninstall.sh
RELEASE=latest    # --version
FROM=auto         # auto | source
WANT_VERSION=""   # what a downloaded or built binary must report
TMP=""
EMAIL=""
CA=""
HTTP_ADDR=":80"
HTTPS_ADDR=":443"
ROOT_USER=root
PASSFILE=""
START=1
PODMAN=1
RESTART=always
KEEP_STORE=1      # --without-store-checkpoint
FIREWALL=""       # --firewall yes|no|ask; a first install asks, an upgrade leaves the firewall alone

say()  { printf '%s\n' "$*"; }
info() { printf '  %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die()  { printf 'error: %s\n' "$*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "$1 is required $2"; }

usage() {
  cat <<'USAGE'
AutoPanel installer

USAGE:
  sudo ./install.sh [OPTIONS]

OPTIONS:
  --binary <path>          Use this autopanel binary (uninstall.sh and the two unit files beside this script)
  --version <tag>          The release to download or build (e.g. v0.1.0). Default: latest
  --source                 Build from source on this host instead of downloading a release
  --email <address>        ACME account contact. A first install asks for it when it is not given
  --ca staging|production  Which Let's Encrypt service issues the certificates. A first install
                           asks when it is not given (staging with no terminal to ask on).
                           staging: test certificates browsers do not trust, loose limits.
                           production: real certificates, strict limits.
  --http <addr>            The gate's plain listener. Default: :80
  --https <addr>           The gate's TLS listener. Default: :443
  --user <name>            The panel's first user. Default: root
  --passphrase-file <path> Read the master passphrase from a 0600 file instead of the terminal
  --restart <policy>       always (default): restart after any exit, and start at boot
                           on-failure: only after a crash;  no: never restart on its own
  --no-start               Install and initialize, but don't start the services
  --without-store-checkpoint
                           Upgrade though a PostgreSQL store cannot be kept (pg_dump is missing, or
                           its schema holds other tables). An upgrade that fails after it changed
                           the store then leaves AutoPanel stopped
  --no-podman              Don't install Podman. Stacks answer services.no_podman until the host has it
  --firewall yes|no|ask    On a host with no firewall on: install ufw (firewalld with dnf) if none is,
                           allow SSH and the gate's ports, and turn it on. A first install asks
                           (Enter is yes); with no terminal, or on an upgrade, the answer is no
                           unless this says yes. A firewall that is on is never changed
  -h, --help               This text
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --binary) BINARY=${2:?}; shift 2 ;;
    --version) RELEASE=${2:?}; shift 2 ;;
    --source) FROM=source; shift ;;
    --email) EMAIL=${2:?}; shift 2 ;;
    --ca) CA=${2:?}; shift 2 ;;
    --http) HTTP_ADDR=${2:?}; shift 2 ;;
    --https) HTTPS_ADDR=${2:?}; shift 2 ;;
    --user) ROOT_USER=${2:?}; shift 2 ;;
    --passphrase-file) PASSFILE=${2:?}; shift 2 ;;
    --restart) RESTART=${2:?}; shift 2 ;;
    --no-start) START=0; shift ;;
    --without-store-checkpoint) KEEP_STORE=0; shift ;;
    --no-podman) PODMAN=0; shift ;;
    --firewall) FIREWALL=${2:?}; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; die "unknown option: $1" ;;
  esac
done

# --- preflight -------------------------------------------------------------

[ "$(id -u)" -eq 0 ] || die "run as root (sudo ./install.sh)"
[ "$(uname -s)" = Linux ] || die "AutoPanel installs on Linux with systemd"
command -v systemctl >/dev/null 2>&1 || die "systemd (systemctl) is required"
case "$RELEASE" in latest|v[0-9]*) ;; *) die "--version is a release tag such as v0.1.0" ;; esac
case "$RELEASE" in *[!A-Za-z0-9._-]*) die "--version is a release tag such as v0.1.0" ;; esac
[ -z "$BINARY" ] || [ "$FROM$RELEASE" = autolatest ] || die "--binary can't be combined with --version or --source"
case "$CA" in ""|staging|production) ;; *) die "--ca is staging or production" ;; esac
case "$RESTART" in always|on-failure|no) ;; *) die "--restart is always, on-failure or no" ;; esac
case "$FIREWALL" in ""|yes|no|ask) ;; *) die "--firewall is yes, no or ask" ;; esac

# One installer at a time.
if command -v flock >/dev/null 2>&1; then
  exec 9>/run/autopanel-install.lock
  flock -n 9 || die "another install.sh is running"
fi

# --- an upgrade that is taken back: begin ------------------------------------
#
# An upgrade is tried before it is used. What is replaced is kept first, and
# the new core is started alone, to say what version it is and nothing else.
# When it does, the upgrade is made to stand; when it does not, everything is
# put back as it was, the store too, and what ran is started again.
#
# Each step is written to $JOURNAL before it is taken, so a run that ends
# anywhere (a failed command, a signal, the power) is taken up by the next one:
#
#   staging       copies are being made; nothing was replaced
#   checkpointed  everything is kept
#   probation     the new files are going in, or the new core is being asked
#   standing      decided: the upgrade is finished from here, never taken back
#   taking-back   it is being put back: from the copies, again if need be
#   restored      all of it is back: only started from here, never copied again
#   stranded      the version before is back and cannot open the store, which was
#                 not kept: it stays down until the store is restored from a
#                 backup or a later release is installed
#
# From the first unit's stop to the decision, and while it is stranded, $FENCE is
# there, and no unit of AutoPanel starts while it is, at a boot or by anyone's
# hand.

ALL="autopanel-gate autopanel-site autopanel-drive autopanel-mail autopanel-core"
PROBATION=autopanel-probation          # the unit a new core is asked in; it is in /run, so a boot forgets it

upgrade_log() { sed -n "s/^$1=//p" "$JOURNAL" 2>/dev/null | head -n 1; }
sum_of() { sha256sum "$1" 2>/dev/null | cut -d' ' -f1; }

# step <name> [key=value ...] writes the step this run takes next, on disk
# before it answers. What the journal held stays, but for a new upgrade, which
# begins with staging. The file is replaced whole: a cut of power leaves the one
# before or this one. Its last line says that it is all there.
step() {
  name=$1
  {
    printf 'step=%s\n' "$1" && shift &&
      { [ "$name" = staging ] || [ ! -f "$JOURNAL" ] || sed -e '/^step=/d' -e '/^end$/d' "$JOURNAL"; } &&
      for line in "$@"; do printf '%s\n' "$line"; done && echo end
  } > "$JOURNAL.new" && sync "$JOURNAL.new" && mv -f "$JOURNAL.new" "$JOURNAL" && sync "$STATE_DIR"
}

# journal_whole: the journal can be read, to its end, and says what an upgrade
# at its step has written. One that does not says nothing of what was decided.
journal_whole() {
  held=$(cat "$JOURNAL" 2>/dev/null) || return 1
  [ "$(printf '%s\n' "$held" | tail -n 1)" = end ] || return 1
  case "$(printf '%s\n' "$held" | head -n 1)" in
    step=staging) ;;
    step=checkpointed|step=probation|step=standing|step=taking-back|step=restored|step=stranded)
      printf '%s\n' "$held" | grep -q '^kept=' && printf '%s\n' "$held" | grep -q '^store-id=.' || return 1 ;;
    step=*) ;; # a later installer's: resume says so
    *) return 1 ;;
  esac
  printf '%s\n' "$held" | grep -q '^from=.' && printf '%s\n' "$held" | grep -q '^to=.' &&
    printf '%s\n' "$held" | grep -qxE 'store=(sqlite|postgres|none)'
}

# fenced: systemd has the fence among the conditions of every unit. A drop-in
# of the host's that is read later can have taken it out again, by an empty
# ConditionPathExists=; the file alone says nothing of that. systemd reads no
# drop-in of a unit that has no file, which the release before may not have:
# such a unit can't start, and is passed over but for "fenced all".
fenced() {
  for u in $ALL; do
    if [ "$(systemctl show -p LoadState --value "$u" 2>/dev/null)" = not-found ]; then
      [ "${1:-}" != all ] || return 1
      continue
    fi
    at=$(busctl call org.freedesktop.systemd1 /org/freedesktop/systemd1 org.freedesktop.systemd1.Manager LoadUnit s "$u.service" 2>/dev/null) || return 1
    at=${at#*\"}
    busctl get-property org.freedesktop.systemd1 "${at%\"}" org.freedesktop.systemd1.Unit Conditions 2>/dev/null |
      grep -qF "\"ConditionPathExists\" false true \"$FENCE\"" || return 1
  done
}
# fence_ready gives each unit its condition. While $FENCE is not there, it holds.
fence_ready() { # [all]
  for u in $ALL; do
    install -d -m 0755 "$UNIT_DIR/$u.service.d" &&
      printf '# install.sh: nothing of AutoPanel starts in the middle of an upgrade.\n[Unit]\nConditionPathExists=!%s\n' "$FENCE" \
        > "$UNIT_DIR/$u.service.d/fence.conf" &&
      sync "$UNIT_DIR/$u.service.d/fence.conf" "$UNIT_DIR/$u.service.d" || return 1
  done
  sync "$UNIT_DIR" && systemctl daemon-reload && fenced "${1:-}"
}
# fence_tried asks it of every unit there will be, before anything is stopped. A
# unit this host does not have yet is there for the question alone, in /run, and
# does nothing: what the host adds to it would else be seen only once the new
# files are in, when nothing could be put back under it.
fence_tried() {
  for u in $ALL; do
    [ "$(systemctl show -p LoadState --value "$u" 2>/dev/null)" != not-found ] ||
      printf '[Unit]\nDescription=asked about by install.sh, and never started\nRefuseManualStart=yes\n[Service]\nExecStart=/bin/true\n' \
        > "$RUN_UNITS/$u.service" || return 1
  done
  held=0
  fence_ready all || held=1
  stand_ins_gone
  return $held
}
stand_ins_gone() {
  for u in $ALL; do rm -f "${RUN_UNITS:?}/$u.service"; done
  systemctl daemon-reload || true
}
# fence_gone takes the conditions away again, where nothing has begun.
fence_gone() {
  for u in $ALL; do
    rm -f "${UNIT_DIR:?}/$u.service.d/fence.conf"
    rmdir "$UNIT_DIR/$u.service.d" 2>/dev/null || true
  done
  systemctl daemon-reload || true
}
fence_up() { fence_ready && : > "$FENCE" && sync "$FENCE" "$STATE_DIR"; }
fence_down() { rm -f "${FENCE:?}" && sync "$STATE_DIR"; }

# stopped: systemd says that the unit is. One on its way, or one it does not
# answer for, is not.
state_of() { systemctl show -p ActiveState --value "$1" 2>/dev/null; }
stopped() { case "$(state_of "$1")" in inactive|failed) return 0 ;; *) return 1 ;; esac; }
stop_all() {
  # The core last: an upload that the drive gives up says so to it.
  for u in $ALL $PROBATION; do systemctl stop "$u" >/dev/null 2>&1 || true; done
  for u in $ALL $PROBATION; do
    if ! stopped "$u"; then
      warn "$u did not stop: systemd says \"$(state_of "$u")\""
      return 1
    fi
  done
}

# tool asks the new binary, which has the answers an older one lacks. It is
# kept until the upgrade has ended, whichever way. It has systemd say what
# environment $ENV_FILE gives the core, and goes by that: nothing here reads
# the file, whose quotes, spaces and continued lines have rules of their own.
tool() { AUTOPANEL_UPGRADE_ENV_FILE=$ENV_FILE "$TOOL" "$@"; }
# settings reads what this script itself needs of it.
settings() {
  set_to=$(tool --settings) || return 1
  ENGINE=$(printf '%s\n' "$set_to" | sed -n 's/^engine=//p')
  SOCKET=$(printf '%s\n' "$set_to" | sed -n 's/^socket=//p')
  case "$ENGINE" in sqlite|postgres) ;; *) return 1 ;; esac
}

# answered <version> <unit> <seconds> <in-use|probation> [old] waits until the
# unit's own process is the one that answers on the control socket, as that
# version and in that part. A core from before it could say its version
# answers "-", which is taken for the one put back (old).
answered() {
  settings || return 1
  waited=0
  while [ "$waited" -lt "$3" ]; do
    case "$(state_of "$2")" in inactive|failed) return 1 ;; esac
    pid=$(systemctl show -p MainPID --value "$2" 2>/dev/null)
    said=$(AUTOPANEL_SOCKET=$SOCKET "$TOOL" --alive 2>/dev/null)
    if [ -n "$said" ] && [ "${said%% *}" = "$pid" ]; then
      case "${said#* }" in
        "$1 $4") return 0 ;;
        "- in-use") [ "${5:-}" != old ] || return 0 ;;
        *) return 1 ;;
      esac
    fi
    sleep 1
    waited=$((waited + 1))
  done
  return 1
}
gate_up() {
  waited=0
  until systemctl is-active --quiet autopanel-gate; do
    [ "$waited" -lt 30 ] || return 1
    sleep 1
    waited=$((waited + 1))
  done
}

# What an upgrade replaces, beside the store: the name each is kept under, and
# its place.
parts() {
  printf '%s\n' "autopanel $PREFIX_BIN/autopanel" "core.service $CORE_UNIT" "gate.service $GATE_UNIT" \
    "site.service $SITE_UNIT" "drive.service $DRIVE_UNIT" "mail.service $MAIL_UNIT" "restart.conf $DROPIN" "uninstall $UNINSTALLER"
}

# keep_all copies it all to $KEPT and says, for the journal, what each copy's
# checksum is and what there was none of.
keep_all() {
  while read -r name place; do
    if [ -f "$place" ]; then cp -p "$place" "$KEPT/$name" || return 1
    else printf 'absent=%s\n' "$name"; fi
  done <<EOF
$(parts)
EOF
  # Which store it is, so that the copy is put back over no other.
  id=$(tool --store-id) || id=""
  [ -n "$id" ] || [ "$1" = none ] || return 1
  printf 'store-id=%s\n' "${id:--}"
  case "$1" in
    sqlite)
      [ -f "$STATE_DIR/autopanel.db" ] || return 1
      # These three are the store. What else lies beside it is somebody's own.
      for f in autopanel.db autopanel.db-wal autopanel.db-shm; do
        [ ! -f "$STATE_DIR/$f" ] || cp -p "$STATE_DIR/$f" "$KEPT/" || return 1
      done ;;
    postgres)
      tool --store-keep "$KEPT" || return 1
      # The dump says which store it is of. Settings that name several servers
      # can lead to one now and to another a moment later.
      if [ ! -s "$KEPT/store.identity" ]; then
        warn "the dump of the PostgreSQL store does not say which store it is of"
        return 1
      fi
      if [ "$(cat "$KEPT/store.identity")" != "$id" ]; then
        warn "$ENV_FILE led to two different PostgreSQL stores, one after the other. Name one server there, then run this again"
        return 1
      fi ;;
    none) ;;
    *) return 1 ;;
  esac
  for f in "$KEPT"/*; do
    sync "$f" || return 1
    s=$(sum_of "$f"); [ -n "$s" ] || return 1
    printf 'kept=%s %s\n' "$s" "${f##*/}"
  done
  sync "$KEPT" "$STATE_DIR" || return 1
  if [ -L "$APPS_DIR" ]; then printf 'apps=%s\n' "$(readlink "$APPS_DIR")"; fi
}
# whole <name>: the kept copy is there and is what was kept.
whole() { grep -qxF "kept=$(sum_of "$KEPT/$1") $1" "$JOURNAL"; }
absent() { grep -qxF "absent=$1" "$JOURNAL"; }
# put_back_file <name> <place>
put_back_file() {
  whole "$1" && cp -p "$KEPT/$1" "$2.back" && sync "$2.back" &&
    [ "$(sum_of "$2.back")" = "$(sum_of "$KEPT/$1")" ] && mv -f "$2.back" "$2" && sync "$(dirname "$2")"
}

# store_back puts the store back, over the store it was taken from: the
# settings may have been changed since to name another.
store_back() {
  if [ "$(upgrade_log store)" != none ]; then
    if ! id=$(tool --store-id) || [ "$id" != "$(upgrade_log store-id)" ]; then
      warn "$ENV_FILE names another store than the one that was kept, or it does not answer. Nothing was written to it"
      return 1
    fi
  fi
  case "$(upgrade_log store)" in
    sqlite)
      # Every file is checked before the first is replaced.
      dbs=$(sed -n -e 's/^kept=[0-9a-f]* \(autopanel\.db\)$/\1/p' -e 's/^kept=[0-9a-f]* \(autopanel\.db-[a-z]*\)$/\1/p' "$JOURNAL")
      [ -n "$dbs" ] || return 1
      for f in $dbs; do whole "$f" || return 1; done
      rm -f "${STATE_DIR:?}/autopanel.db" "${STATE_DIR:?}/autopanel.db-wal" "${STATE_DIR:?}/autopanel.db-shm" || return 1
      for f in $dbs; do put_back_file "$f" "$STATE_DIR/$f" || return 1; done ;;
    postgres) whole store.dump && tool --store-restore "$KEPT" "$(upgrade_log store-id)" ;;
    none) ;; # not kept: opens says whether the version before can use it
    *) return 1 ;;
  esac
}

# opens: the version that was put back can open the store as it is now. That
# is only in question for one that was not kept, or that it could not open
# before this upgrade either: needs is the last script it knows.
opens() {
  needs=$(upgrade_log needs)
  [ -z "$needs" ] || [ "$(tool --store-head)" = "$needs" ]
}
strand() {
  step stranded || { warn "$JOURNAL could not be written; run this again"; exit 1; }
  tidy_apps
  warn "AutoPanel $(upgrade_log from) is back and is NOT started, at a boot neither: a newer version changed the PostgreSQL store, which was not kept, and this one cannot open it"
  warn "install a later release, or restore the store from a backup and run this again, which then starts $(upgrade_log from)"
}

forget_probation() {
  systemctl reset-failed "$PROBATION" >/dev/null 2>&1 || true
  rm -f "${RUN_UNITS:?}/${PROBATION:?}.service" "${RUN_UNITS:?}/${PROBATION:?}.service.d"/*
  systemctl daemon-reload || true
}
# forget_upgrade ends it: the journal first, for the copies mean nothing
# without it and are cleared by any later run.
forget_upgrade() {
  rm -f "${JOURNAL:?}" && sync "$STATE_DIR"
  rm -rf "${KEPT:?}" "${TOOL_KEPT:?}"
  [ ! -f "$RUN_UNITS/$PROBATION.service" ] || forget_probation
  tidy_apps
}
start_ran() {
  [ -z "$(upgrade_log ran)" ] || systemctl restart autopanel-core || true
}

# forget_staging: nothing was replaced, so what ran only has to run again.
forget_staging() {
  if [ -n "$(upgrade_log needs)" ] && ! opens; then
    strand
  elif fence_down; then
    start_ran
    forget_upgrade
  else
    warn "$FENCE could not be removed, so nothing was started; run this again"
  fi
}

# take_back puts everything back from the copies, which stay where they are,
# and starts what ran only when all of it is what was kept. It does not return.
take_back() {
  set +e
  trap '' INT TERM HUP PIPE
  say "Putting back AutoPanel $(upgrade_log from)"
  step taking-back
  fence_up || { warn "the units could not be kept from starting; nothing was put back"; exit 1; }
  if ! stop_all; then
    warn "nothing was put back: the store may still be written to. Stop it, then run this again"
    exit 1
  fi
  forget_probation
  not_back=""
  while read -r name place; do
    if absent "$name"; then rm -f "${place:?}" || not_back="$not_back $place"
    else put_back_file "$name" "$place" || not_back="$not_back $place"; fi
  done <<EOF
$(parts)
EOF
  apps=$(upgrade_log apps)
  if [ -n "$apps" ]; then
    { [ -d "$SHARE_DIR/$apps" ] && ln -sfn "$apps" "$APPS_DIR.next" && mv -T "$APPS_DIR.next" "$APPS_DIR"; } || not_back="$not_back $APPS_DIR"
  else
    rm -f "${APPS_DIR:?}"
  fi
  systemctl daemon-reload || not_back="$not_back (systemd did not read the units)"
  store_back || not_back="$not_back the-store"
  if [ -n "$not_back" ]; then
    warn "not put back:$not_back"
    warn "nothing of AutoPanel was started. What was kept is in $KEPT; once the cause is gone, run this again"
    exit 1
  fi
  sync
  if ! opens; then
    strand
    exit 1
  fi
  step restored || { warn "$JOURNAL could not be written, so nothing was started; run this again"; exit 1; }
  start_old
}

# start_old starts what was put back. It does not return.
start_old() {
  set +e
  trap '' INT TERM HUP PIPE
  from=$(upgrade_log from) to=$(upgrade_log to) ran=$(upgrade_log ran)
  fence_down || { warn "$FENCE could not be removed; run this again"; exit 1; }
  start_ran
  if [ -z "$ran" ]; then
    forget_upgrade
    warn "the upgrade to $to was taken back: $from is installed. It was not running before, and is not started. To start it: sudo systemctl start autopanel-core autopanel-gate"
  elif answered "$from" autopanel-core 90 in-use old && gate_up; then
    forget_upgrade
    warn "the upgrade to $to was taken back: $from runs again, with the store as it was"
  else
    warn "$from was put back and did not start; see journalctl -u autopanel-core -u autopanel-gate, then run this again"
    warn "what was kept is still in $KEPT"
  fi
  exit 1
}

# stand finishes an upgrade that was decided on.
stand() {
  set +e
  trap '' INT TERM HUP PIPE
  systemctl stop "$PROBATION" >/dev/null 2>&1
  if ! stopped "$PROBATION"; then # one writer at a time
    warn "the new core's trial did not stop: systemd says \"$(state_of "$PROBATION")\". Run this again to finish the upgrade"
    exit 1
  fi
  forget_probation
  fence_down || { warn "$FENCE could not be removed; run this again to finish the upgrade"; exit 1; }
  systemctl enable autopanel-core >/dev/null 2>&1
  systemctl restart autopanel-core
  if ! { answered "$(upgrade_log to)" autopanel-core 90 in-use && gate_up; }; then
    systemctl --no-pager status autopanel-core autopanel-gate
    warn "AutoPanel $(upgrade_log to) answered when it was tried, was made to stand, and did not start: see journalctl -u autopanel-core -u autopanel-gate"
    warn "it is not put back, for it may have acted since. What ran before is in $KEPT. Run this again to try it once more"
    exit 1
  fi
  forget_upgrade
  set -e
  trap 'exit 130' INT TERM HUP
  trap - PIPE
  info "autopanel-core and autopanel-gate are running"
}

# on_exit is how a run ends that did not come to the decision.
on_exit() {
  code=$?
  set +e
  trap - EXIT
  trap '' INT TERM HUP PIPE
  if [ -e "$JOURNAL" ] && ! journal_whole; then
    warn "$JOURNAL cannot be read, so nothing was put back and nothing started; what was kept is in $KEPT"
    cleanup
    exit 1
  fi
  case "$(upgrade_log step)" in
    staging)
      if [ -n "$(upgrade_log ran)" ]; then warn "nothing was replaced; starting what ran"
      else warn "nothing was replaced. AutoPanel was not running before, and is not started. To start it: sudo systemctl start autopanel-core autopanel-gate"; fi
      forget_staging ;;
    checkpointed|probation)
      ( take_back )
      [ "$code" -ne 0 ] || code=1 ;;
    standing) warn "the upgrade stands and is not finished: run this again" ;;
  esac
  cleanup
  exit "$code"
}

# resume takes up a run that did not end.
resume() {
  ls -A "$STATE_DIR" >/dev/null 2>&1 || [ ! -e "$STATE_DIR" ] || die "$STATE_DIR cannot be read; nothing was changed"
  if [ ! -e "$JOURNAL" ] && [ ! -L "$JOURNAL" ]; then
    # The fence comes after the journal and goes before it. By itself it says
    # that an upgrade was under way, and not how far it was.
    [ ! -e "$FENCE" ] || die "an upgrade did not end, and $JOURNAL, which says how far it came, is not there. Nothing was changed and nothing started: what it had kept is in $KEPT. Once what is installed and its store belong together, remove $FENCE and run this again"
    # What an upgrade that had just ended, or had not begun, left. A folder of
    # copies with no unit in it is an earlier installer's: the store it kept.
    [ ! -f "$KEPT/core.service" ] || rm -rf "${KEPT:?}"
    rm -f "${TOOL_KEPT:?}"
    [ ! -f "$RUN_UNITS/$PROBATION.service" ] || forget_probation
    stand_ins_gone
    tidy_apps
    return 0
  fi
  journal_whole ||
    die "an upgrade did not end, and $JOURNAL, which says how far it came, cannot be read or is not whole. Nothing was changed and nothing started: what it had kept is in $KEPT. Once what is installed and its store belong together, remove $JOURNAL and $FENCE and run this again"
  [ "$START" -eq 1 ] || die "an upgrade did not end; run this without --no-start to take it up"
  if [ -x "$TOOL_KEPT" ]; then TOOL=$TOOL_KEPT; else TOOL=$PREFIX_BIN/autopanel; fi
  case "$(upgrade_log step)" in
    staging)
      say "An upgrade ended before it replaced anything. Starting again"
      forget_staging ;;
    checkpointed|probation|taking-back)
      say "An upgrade did not end. It is taken back"
      take_back ;;
    stranded)
      if opens; then
        say "The store can be opened again by AutoPanel $(upgrade_log from)"
        step restored || die "$JOURNAL could not be written; run this again"
        start_old
      fi
      say "AutoPanel $(upgrade_log from) cannot open its store; a later release may" ;;
    restored)
      say "An upgrade was put back and not started"
      start_old ;;
    standing)
      say "Finishing the upgrade to $(upgrade_log to)"
      stand
      say "Done. Run this again to install a later release."
      exit 0 ;;
    *) die "$JOURNAL names a step this installer does not know: use a later one" ;;
  esac
}

# runs <unit> <mode>: all that systemd starts for the unit is the installed
# binary in that mode, as root.
runs() {
  shown=$(systemctl show -p ExecStart --value "$1" 2>/dev/null)
  [ "$(printf '%s\n' "$shown" | grep -c 'argv\[\]=')" -eq 1 ] || return 1
  case "$shown" in *"argv[]=$PREFIX_BIN/autopanel $2 ;"*) ;; *) return 1 ;; esac
  case "$(systemctl show -p User --value "$1" 2>/dev/null)" in ""|root) ;; *) return 1 ;; esac
}
# same_store <unit>: the unit's core opens the store that $ENV_FILE and
# $STATE_DIR name, which is the one that is kept, and answers where it is
# asked. What the file itself may not say, tool refuses.
same_store() {
  [ "$(systemctl show -p EnvironmentFiles --value "$1")" = "$ENV_FILE (ignore_errors=no)" ] &&
    [ "$(systemctl show -p StateDirectory --value "$1")" = "${STATE_DIR##*/}" ] || return 1
  case "$(systemctl show -p RuntimeDirectory --value "$1")" in "autopanel-core "*) ;; *) return 1 ;; esac
  for p in RootDirectory RootImage BindPaths BindReadOnlyPaths TemporaryFileSystem PassEnvironment UnsetEnvironment; do
    [ -z "$(systemctl show -p "$p" --value "$1")" ] || return 1
  done
  ! systemctl show -p Environment --value "$1" | grep -qE '(AUTOPANEL_(STORE_ENGINE|POSTGRES_DSN|STATE_DIR|SOCKET)|(STATE|RUNTIME)_DIRECTORY|PG[A-Z]+)='
}

# only_itself <unit>: starting and stopping the unit runs its one command and
# nothing else: no hook beside it, and no other service with it or after it.
only_itself() {
  # Nor what a start or an end of it would have systemd do to the host.
  for p in FailureAction SuccessAction StartLimitAction JobTimeoutAction; do
    case "$(systemctl show -p "$p" --value "$1")" in ""|none) ;; *) why="$p"; return 1 ;; esac
  done
  [ -z "$(systemctl show -p PAMName --value "$1")" ] || { why="PAMName"; return 1; }
  case "$(systemctl show -p DynamicUser --value "$1")" in ""|no) ;; *) why="DynamicUser"; return 1 ;; esac
  for p in ExecCondition ExecStartPre ExecStartPost ExecReload ExecStop ExecStopPost; do
    [ -z "$(systemctl show -p "$p" --value "$1")" ] || { why="$p"; return 1; }
  done
  for p in Wants Requires Requisite BindsTo Upholds OnSuccess OnFailure Conflicts PropagatesStopTo; do
    for other in $(systemctl show -p "$p" --value "$1"); do
      case "$p $other" in
        "Conflicts shutdown.target"|"Wants network-online.target"|"Requires sysinit.target"|"Requires "*.slice|"Requires "*.mount|"Wants "*.mount) ;;
        *) why="$p=$other"; return 1 ;;
      esac
    done
  done
}

# is_trial: the trial's unit, as systemd has it, tries the new core and does
# nothing else. why says what is in the way.
is_trial() {
  why="its command"
  runs "$PROBATION" --probation && [ "$(systemctl show -p Restart --value "$PROBATION")" = no ] || return 1
  why="where it finds its store"
  same_store "$PROBATION" || return 1
  why="its environment, which is not the core's"
  [ "$(systemctl show -p Environment --value "$PROBATION")" = "$(systemctl show -p Environment --value autopanel-core)" ] || return 1
  only_itself "$PROBATION"
}

# make_trial writes the unit the new core is tried in: the release's own, with
# the environment that the host gives the core and nothing else of the host's.
# It is in /run, so a boot forgets it, and the fence does not name it. What the
# host adds to every service systemd adds here too: is_trial then refuses it.
make_trial() {
  why="writing it"
  given=$(systemctl show -p Environment --value autopanel-core | sed 's/%/%%/g')
  forget_probation
  d=$RUN_UNITS/$PROBATION.service.d
  install -d -m 0755 "$d" && cp "$FILES/autopanel-core.service" "$RUN_UNITS/$PROBATION.service" || return 1
  {
    printf '[Unit]\nDescription=AutoPanel, a new version being tried by install.sh\n[Service]\n'
    printf 'ExecStart=\nExecStart=%s --probation\nRestart=no\n' "$PREFIX_BIN/autopanel"
    printf 'ExecCondition=\nExecStartPre=\nExecStartPost=\nExecReload=\nExecStop=\nExecStopPost=\n'
    printf 'Environment=\n'
    [ -z "$given" ] || printf 'Environment=%s\n' "$given"
  } > "$d/zzz-probation.conf" && systemctl daemon-reload && is_trial
}

# can_upgrade refuses, before anything is changed, a host whose units or whose
# store this could not put back. It sets STORE and NEEDS.
can_upgrade() {
  for u in $ALL; do
    [ "$(systemctl show -p NeedDaemonReload --value "$u" 2>/dev/null)" != yes ] ||
      die "$u was edited and systemd has not read it: run systemctl daemon-reload first; nothing was changed"
  done
  runs autopanel-core --core ||
    die "autopanel-core.service does not run $PREFIX_BIN/autopanel --core as root: it was set up otherwise, and this cannot upgrade it; nothing was changed"
  same_store autopanel-core ||
    die "the core's unit or $ENV_FILE sets the store in a way this cannot follow: AUTOPANEL_STORE_ENGINE and AUTOPANEL_POSTGRES_DSN belong in $ENV_FILE, and the state in $STATE_DIR; nothing was changed"
  settings || die "what $ENV_FILE sets could not be read, or sets the store in a way this cannot follow; nothing was changed"
  STORE=$ENGINE
  NEEDS=""
  why=""
  if [ "$STORE" = postgres ]; then
    code=0
    said=$(tool --store-can-keep 2>&1) || code=$?
    case $code in
      0) ;;
      3) why="that needs pg_dump, pg_restore and psql (your distribution's postgresql-client), which are not installed" ;;
      *) why=$said ;;
    esac
  fi
  if [ -n "$why" ]; then
    [ "$KEEP_STORE" -eq 0 ] ||
      die "the PostgreSQL store cannot be kept, to be put back if the upgrade fails: $why. Nothing was changed. --without-store-checkpoint upgrades all the same"
    STORE=none
    if ! NEEDS=$(tool --store-head) || [ -z "$NEEDS" ]; then die "the store could not be read; nothing was changed"; fi
    warn "the store is not kept: if the new version changes it and then fails, the old one cannot open it"
  fi
  if ! make_trial; then
    added=$(systemctl show -p DropInPaths --value "$PROBATION" | tr ' ' '\n' | grep -v zzz-probation.conf | tr '\n' ' ')
    forget_probation
    die "the new version cannot be tried by itself, because of $why. This host's settings for every service change it: ${added:-none was found}. Nothing was changed"
  fi
  if ! fence_tried; then
    forget_probation
    [ -e "$FENCE" ] || fence_gone
    die "systemd does not keep AutoPanel's units from starting in the middle of an upgrade: a drop-in of this host's clears their conditions (an empty ConditionPathExists=), or busctl does not answer. Nothing was changed"
  fi
}

upgrade() {
  from=$("$PREFIX_BIN/autopanel" --version 2>/dev/null) || from="autopanel unknown"
  from=${from#autopanel } to=${VERSION#autopanel }
  say "Upgrading $from to $to"
  TOOL=$BINARY
  can_upgrade
  ran=""
  for u in $ALL; do stopped "$u" || ran="$ran $u"; done
  if [ "$(upgrade_log step)" = stranded ]; then # what the version now installed needs, and what ran, are older than this
    ran=$(upgrade_log ran) NEEDS=$(upgrade_log needs)
  fi
  rm -rf "${KEPT:?}" # an earlier installer's, or an ended upgrade's
  install -m 0755 "$BINARY" "$TOOL_KEPT"
  sync "$TOOL_KEPT" "$PREFIX_BIN"
  TOOL=$TOOL_KEPT
  trap on_exit EXIT
  trap 'exit 130' INT TERM HUP PIPE # a lost connection too
  step staging "from=$from" "to=$to" "store=$STORE" "needs=$NEEDS" "ran=${ran# }"
  info "AutoPanel stops here, and its sites with it, until the new version answers"
  fence_up || die "the units could not be kept from starting"
  stop_all || die "AutoPanel did not stop"
  install -d -m 0700 "$KEPT"
  kept=$(keep_all "$STORE") || die "what is installed now could not be kept: is there room in $STATE_DIR?"
  step checkpointed "$kept" # each line of it is one of the journal's
  info "kept what is installed, and its store, in $KEPT"
  step probation
  install_files
  # Made again: the release's own unit may give the core another environment
  # than the one that was there when the upgrade was looked at.
  make_trial || die "the new version cannot be tried by itself, because of $why"
  fenced all || die "the new units could be started in the middle of the upgrade"
  systemctl start "$PROBATION" || true # the answer says how it went
  # A large store takes a while to bring up to date: it is given an hour as
  # long as it runs, and one that has stopped is not waited for.
  if ! answered "$to" "$PROBATION" 3600 probation; then
    journalctl -u "$PROBATION" -n 15 --no-pager -o cat >&2 2>/dev/null || true
    die "the new AutoPanel did not answer as $to"
  fi
  info "$to answers"
  # The decision may outlive a cut of power, so what it is about has to: every
  # file that was installed is on its disk first, whichever disk that is.
  sync
  step standing
  stand
}
# --- an upgrade that is taken back: end --------------------------------------

# tidy_apps removes the browser applications' files that nothing serves.
tidy_apps() {
  for old in "$SHARE_DIR"/bundle.*; do
    [ ! -d "$old" ] || [ "${old##*/}" = "$(readlink "$APPS_DIR" 2>/dev/null)" ] || rm -rf "${old:?}"
  done
}

# An upgrade that did not end is taken up before anything else is looked at.
resume

# What a first install needs is checked here, before anything is changed: a
# refused install leaves the host as it was.
# have_tty opens the terminal rather than testing the node: /dev/tty is
# readable by mode even when the process has no controlling terminal.
have_tty() { ( : <>/dev/tty ) 2>/dev/null; }
# valid_email admits only what an address needs: the value is written to the
# service's environment file, so no spaces, quotes or other shell characters.
valid_email() {
  case "$1" in *[!A-Za-z0-9@._+-]*|"") return 1 ;; esac
  case "$1" in ?*@?*.?*) return 0 ;; *) return 1 ;; esac
}
# ask_email asks on the terminal, so it works when the script itself is piped in.
ask_email() {
  {
    printf "\nAutoPanel gets its certificates from Let's Encrypt, which asks for a contact\n"
    printf "address for the account. It is sent only to Let's Encrypt.\n"
  } >/dev/tty
  tries=0
  while [ "$tries" -lt 3 ]; do
    printf 'Contact email: ' >/dev/tty
    IFS= read -r EMAIL </dev/tty || EMAIL=""
    if valid_email "$EMAIL"; then return 0; fi
    printf '  That is not an email address. Try again.\n' >/dev/tty
    tries=$((tries + 1))
  done
  die "no email address was given; nothing was installed"
}
if [ ! -f "$ENV_FILE" ]; then
  if [ -z "$EMAIL" ]; then
    have_tty || die "--email is required on a first install when there is no terminal to ask on (the ACME account's contact)"
    ask_email
  fi
  valid_email "$EMAIL" || die "--email $EMAIL is not an email address"
fi

# ask_ca asks which Let's Encrypt directory issues the certificates. The choice
# is not obvious, and the wrong one is costly either way: staging certificates
# are trusted by nothing, and production locks a misconfigured host out.
ask_ca() {
  {
    printf "\nWhich Let's Encrypt service should issue the certificates?\n\n"
    printf "  1) staging     Test certificates. Browsers do NOT trust them. Use it to check\n"
    printf "                 that DNS and ports 80 and 443 are right: its limits are loose,\n"
    printf "                 so a mistake costs nothing.\n"
    printf "  2) production  Real certificates, trusted by browsers. Its limits are strict:\n"
    printf "                 a name that keeps failing is refused for an hour or more.\n\n"
    printf "You can change it later in the panel: Certs, then Type.\n"
  } >/dev/tty
  tries=0
  while [ "$tries" -lt 3 ]; do
    printf 'Choice [1]: ' >/dev/tty
    IFS= read -r answer </dev/tty || answer=""
    case "$answer" in
      ""|1|s|staging) CA=staging; return 0 ;;
      2|p|production) CA=production; return 0 ;;
    esac
    printf '  Type 1 for staging or 2 for production.\n' >/dev/tty
    tries=$((tries + 1))
  done
  die "no certificate service was chosen; nothing was installed"
}
if [ ! -f "$ENV_FILE" ] && [ -z "$CA" ]; then
  if have_tty; then
    ask_ca
  else
    CA=staging # no terminal to ask on: the safe one, and the closing lines say so
  fi
fi
# The firewall: asked on a first install, before anything changes, and only
# when no firewall is on. A firewall that is on is the administrator's.
firewall_on() {
  { command -v ufw >/dev/null 2>&1 && LC_ALL=C ufw status 2>/dev/null | grep -q '^Status: active'; } ||
    { command -v firewall-cmd >/dev/null 2>&1 && [ "$(firewall-cmd --state 2>/dev/null)" = running ]; }
}
port_of() { printf '%s' "${1##*:}"; }
ask_firewall() {
  printf '\nNo firewall is on. Turn one on, allowing only SSH and the panel'"'"'s ports (%s, %s)?\n' \
    "$(port_of "$HTTP_ADDR")" "$(port_of "$HTTPS_ADDR")" >/dev/tty
  printf '  System → Firewall changes it later. [Y/n] ' >/dev/tty
  IFS= read -r answer </dev/tty || answer=n
  case "$answer" in ""|y|Y|yes|Yes) FIREWALL=yes ;; *) FIREWALL=no ;; esac
}
if [ -z "$FIREWALL" ] || [ "$FIREWALL" = ask ]; then
  if firewall_on; then
    FIREWALL=no
  elif [ "$FIREWALL" = ask ] || [ ! -f "$ENV_FILE" ]; then
    if have_tty; then ask_firewall; else FIREWALL=no; fi
  else
    FIREWALL=no # an upgrade never touches the firewall unless asked
  fi
fi
if [ ! -f "$KEYFILE" ]; then
  if [ -n "$PASSFILE" ]; then
    [ -f "$PASSFILE" ] || die "no passphrase file at $PASSFILE"
    case "$(stat -c %a "$PASSFILE")" in 600|400) ;; *) die "$PASSFILE must be mode 0600" ;; esac
  else
    have_tty || die "the master passphrase needs a terminal (or --passphrase-file)"
  fi
fi

# --- the release files -------------------------------------------------------
# Found beside this script, downloaded, or built: all in a temporary directory,
# so a refused or failed fetch still leaves the host as it was.

# shellcheck disable=SC2317  # reached through the trap
cleanup() { [ -z "$TMP" ] || rm -rf "$TMP"; }
trap cleanup EXIT
trap 'exit 130' INT TERM

# A release from before AutoPanel ran as two services has other files than
# this installer installs. It is refused before anything on the host changes.
OLD_RELEASE="that release is from before AutoPanel ran as two services, and this installer cannot install it; nothing was installed. Choose a later release with --version, or use the install.sh inside that release's tarball"

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) ARCH="" ;;
  esac
}

# resolve_latest prints the latest release's tag, or fails when there is none.
# It follows the /releases/latest redirect rather than the API, which is
# rate-limited for unauthenticated callers and would need a JSON parser.
resolve_latest() {
  url=$(curl -fsSL -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest" 2>/dev/null) || return 1
  tag=${url##*/}
  case "$tag" in v[0-9]*) printf '%s\n' "$tag" ;; *) return 1 ;; esac
}

# verify_sha256 <file> <file holding "<sum>  <name>">. It fails closed: an
# empty or unreadable side is a failure, never two empty strings that match.
verify_sha256() {
  [ -s "$1" ] || die "the downloaded $1 is missing or empty"
  [ -s "$2" ] || die "the checksum file $2 is missing or empty"
  command -v sha256sum >/dev/null 2>&1 || die "sha256sum is required to verify the download"
  want=$(cut -d' ' -f1 < "$2")
  got=$(sha256sum "$1" | cut -d' ' -f1)
  [ -n "$want" ] || die "no checksum could be read from $2"
  [ -n "$got" ] || die "no checksum could be computed for $1"
  [ "$want" = "$got" ] || die "checksum mismatch for $(basename "$1"): expected $want, got $got; nothing was installed"
  info "checksum verified"
}

# download <tag> fetches and unpacks the release tarball. It returns 1 when the
# release isn't there to download; a bad checksum or a bad tarball stops the install.
download() {
  asset=autopanel-$1-linux-$ARCH.tar.gz
  base=https://github.com/$REPO/releases/download/$1
  info "downloading $asset"
  curl -fsSL -o "$TMP/$asset" "$base/$asset" 2>/dev/null || return 1
  curl -fsSL -o "$TMP/$asset.sha256" "$base/$asset.sha256" 2>/dev/null || return 1
  verify_sha256 "$TMP/$asset" "$TMP/$asset.sha256"
  tar -xzf "$TMP/$asset" -C "$TMP" || die "$asset could not be unpacked"
  FILES=$TMP/autopanel-$1-linux-$ARCH
  [ -f "$FILES/autopanel-core.service" ] || die "$OLD_RELEASE"
  BINARY=$FILES/autopanel
  WANT_VERSION=$1
}

go_version_ok() {
  raw=$(go env GOVERSION 2>/dev/null || true) # go1.26.9
  raw=${raw#go}
  major=${raw%%.*}
  rest=${raw#*.}
  minor=${rest%%.*}
  case "$major$minor" in *[!0-9]*|"") return 1 ;; esac
  [ "$major" -gt "$MIN_GO_MAJOR" ] && return 0
  [ "$major" -eq "$MIN_GO_MAJOR" ] && [ "$minor" -ge "$MIN_GO_MINOR" ] && return 0
  return 1
}

# build_source <ref> builds the binary from the repository at a tag or branch.
build_source() {
  need git "to build from source"
  need go "to build from source (or pass --binary with one built elsewhere)"
  go_version_ok || die "Go $MIN_GO_MAJOR.$MIN_GO_MINOR or later is required to build from source (found ${raw:-none})"
  info "cloning $REPO at $1"
  git clone --quiet --depth 1 --branch "$1" "https://github.com/$REPO.git" "$TMP/src" >/dev/null 2>&1 \
    || die "could not clone $REPO at $1"
  [ -f "$TMP/src/deploy/autopanel-core.service" ] || die "$OLD_RELEASE"
  WANT_VERSION=$(git -C "$TMP/src" describe --tags --always) || die "could not read the source's version"
  info "building $WANT_VERSION (go $(go env GOVERSION), CGO disabled)"
  mkdir "$TMP/build"
  ( cd "$TMP/src" && CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/$REPO/app.Version=$WANT_VERSION" \
      -o "$TMP/build/autopanel" ./cmd/autopanel ) || die "the build failed; nothing was installed"
  cp "$TMP/src/uninstall.sh" "$TMP/src/deploy/autopanel-core.service" "$TMP/src/deploy/autopanel-gate.service" "$TMP/src/deploy/autopanel-site.service" "$TMP/src/deploy/autopanel-drive.service" "$TMP/src/deploy/autopanel-mail.service" "$TMP/build/" \
    || die "the source has no uninstall.sh or units"
  FILES=$TMP/build
  BINARY=$FILES/autopanel
}

fetch() {
  need curl "to download a release"
  need tar "to unpack a release"
  detect_arch
  TMP=$(mktemp -d) || die "could not create a temporary directory"
  tag=$RELEASE
  if [ "$tag" = latest ]; then tag=$(resolve_latest) || tag=""; fi
  if [ "$FROM" = auto ] && [ -n "$tag" ] && [ -n "$ARCH" ] && download "$tag"; then
    return
  fi
  if [ "$FROM" = auto ]; then
    if [ -z "$tag" ]; then warn "no release to download yet; building main from source"
    else warn "no release tarball for $tag on linux/$(uname -m); building it from source"; fi
  fi
  build_source "${tag:-main}"
}

if [ -n "$BINARY" ]; then
  [ -f "$BINARY" ] || die "no binary at $BINARY"
  FILES=$HERE
elif [ "$FROM$RELEASE" = autolatest ] && [ -f "$HERE/autopanel" ] && [ -f "$HERE/autopanel-core.service" ] && [ -f "$HERE/uninstall.sh" ]; then
  BINARY=$HERE/autopanel
  FILES=$HERE
else
  fetch
fi
[ -f "$FILES/autopanel-core.service" ] || die "autopanel-core.service is missing from $FILES"
[ -f "$FILES/autopanel-gate.service" ] || die "autopanel-gate.service is missing from $FILES"
[ -f "$FILES/autopanel-site.service" ] || die "autopanel-site.service is missing from $FILES"
[ -f "$FILES/autopanel-drive.service" ] || die "autopanel-drive.service is missing from $FILES"
[ -f "$FILES/autopanel-mail.service" ] || die "autopanel-mail.service is missing from $FILES"
[ -f "$FILES/uninstall.sh" ] || die "uninstall.sh is missing from $FILES"
VERSION=$("$BINARY" --version 2>/dev/null) || die "$BINARY does not run on this host"
# The binary must be the one asked for: compare the version token exactly.
[ -z "$WANT_VERSION" ] || [ "${VERSION#autopanel }" = "$WANT_VERSION" ] \
  || die "the binary reports \"${VERSION#autopanel }\", not $WANT_VERSION; nothing was installed"
say "Installing $VERSION"

# An install from before the two services has one unit, autopanel.service,
# running as the service user. It keeps serving until step 5 moves it over.
MIGRATE=0
if [ -f "$OLD_UNIT" ]; then
  MIGRATE=1
  [ "$START" -eq 1 ] || die "this host runs the one-service AutoPanel; moving it to the two services needs them started, to check them (run without --no-start)"
fi

# --- 1. the gate's user ------------------------------------------------------

if id "$SVC_USER" >/dev/null 2>&1; then
  info "user $SVC_USER exists"
else
  useradd --system --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin "$SVC_USER"
  info "created system user $SVC_USER"
fi
# The sites' serving process: a user of its own, never in the gate's group.
if id "$SITE_USER" >/dev/null 2>&1; then
  info "user $SITE_USER exists"
else
  useradd --system --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin "$SITE_USER"
  info "created system user $SITE_USER"
fi
install -d -m 0755 -o root -g root "$SITE_DIR"
# The drive's process: a user of its own too, never in the gate's group.
if id "$DRIVE_USER" >/dev/null 2>&1; then
  info "user $DRIVE_USER exists"
else
  useradd --system --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin "$DRIVE_USER"
  info "created system user $DRIVE_USER"
fi
# The mail page's process: a user of its own, never in the gate's group. The
# mail server's management port admits it beside root (the loopback rule).
if id "$MAIL_USER" >/dev/null 2>&1; then
  info "user $MAIL_USER exists"
else
  useradd --system --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin "$MAIL_USER"
  info "created system user $MAIL_USER"
fi

# --- 2. the binary and the units ---------------------------------------------

# The browser applications' files, the release's own: root's, read-only for
# everyone else. Each release's are a directory of their own, and $APPS_DIR is
# a link to one that is whole: it goes from the old to the new in one step.
# The old one is removed by tidy_apps, once nothing can go back to it. Stopped
# anywhere, this leaves the link as it was or as it shall be.
place_apps() {
  install -d -m 0755 "$SHARE_DIR"
  next=$(mktemp -d "$SHARE_DIR/bundle.XXXXXX")
  cp -R "$FILES/apps/." "$next/"
  find "$next" -type d -exec chmod 0755 {} +
  find "$next" -type f -exec chmod 0644 {} +
  chown -R root:root "$next"
  ln -sfn "${next##*/}" "$APPS_DIR.next"
  mv -T "$APPS_DIR.next" "$APPS_DIR"
}
# install_files puts the release's files in their places.
install_files() {
  install -m 0755 "$BINARY" "$PREFIX_BIN/autopanel"
  install -m 0644 "$FILES/autopanel-core.service" "$CORE_UNIT"
  install -m 0644 "$FILES/autopanel-gate.service" "$GATE_UNIT"
  install -m 0644 "$FILES/autopanel-site.service" "$SITE_UNIT"
  install -m 0644 "$FILES/autopanel-drive.service" "$DRIVE_UNIT"
  install -m 0644 "$FILES/autopanel-mail.service" "$MAIL_UNIT"
  if [ -d "$FILES/apps" ]; then # a build from source may have none
    place_apps
  fi
  if [ "$RESTART" = always ]; then
    rm -f "$DROPIN"
  else
    install -d -m 0755 "$(dirname "$DROPIN")"
    printf '[Service]\nRestart=%s\n' "$RESTART" > "$DROPIN"
    info "restart policy: $RESTART ($DROPIN)"
  fi
  install -d -m 0755 "$(dirname "$UNINSTALLER")"
  install -m 0755 "$FILES/uninstall.sh" "$UNINSTALLER"
  systemctl daemon-reload
  info "installed $PREFIX_BIN/autopanel, its units and $UNINSTALLER"
}

# TRIED: this is an upgrade, and is tried before it is used (step 5 does all
# of it). It is not when the services are not to be started, or when the
# release asked for is from before a core could be tried.
TRIED=0
if [ "$MIGRATE" -eq 0 ] && [ "$START" -eq 1 ] && [ -x "$PREFIX_BIN/autopanel" ] && [ -f "$CORE_UNIT" ] && [ -f "$KEYFILE" ] && [ -f "$ENV_FILE" ]; then
  if "$BINARY" --contracts 2>/dev/null | grep -q '"sys.alive"'; then
    TRIED=1
  elif [ -f "$JOURNAL" ]; then
    die "$VERSION is older than what changed the store, and cannot take over; nothing was changed"
  else
    warn "$VERSION is from before an upgrade could be tried first: if it does not start, it is not taken back"
  fi
fi

# The binary being replaced is kept until the new services have started: a
# move from the one service that fails puts it back.
PREV_BIN=$PREFIX_BIN/autopanel.previous
if [ "$MIGRATE" -eq 1 ] && [ -f "$PREFIX_BIN/autopanel" ]; then
  cp -p "$PREFIX_BIN/autopanel" "$PREV_BIN"
fi
if [ "$TRIED" -eq 0 ]; then
  install_files
  tidy_apps
fi

# --- 3. configuration and key directories ------------------------------------

# Everything here is the core's, so root's: the gate's user reads none of it.
# own_by_core is also what step 5 runs once the one service has stopped.
own_by_core() {
  install -d -m 0700 -o root -g root "$CONF_DIR" "$KEY_DIR" "$STATE_DIR"
  chown -R root:root "$CONF_DIR" "$STATE_DIR"
  [ ! -f "$ENV_FILE" ] || chmod 0600 "$ENV_FILE"
}
# own_by_service puts the one service's ownership back, for a move that failed.
own_by_service() {
  chown root:"$SVC_USER" "$CONF_DIR"; chmod 0750 "$CONF_DIR"
  [ ! -f "$ENV_FILE" ] || { chown root:"$SVC_USER" "$ENV_FILE"; chmod 0640 "$ENV_FILE"; }
  chown -R "$SVC_USER":"$SVC_USER" "$KEY_DIR" "$STATE_DIR"
}
if [ "$MIGRATE" -eq 0 ]; then
  own_by_core
fi
if [ -f "$ENV_FILE" ]; then
  info "kept $ENV_FILE"
  [ -z "$EMAIL$CA" ] || info "(--email and --ca apply only to a first install; edit $ENV_FILE to change them)"
else
  umask 077 # --email was checked in the preflight
  {
    printf '# Written by install.sh. root, 0600: only the core reads it. Holds no secrets:\n'
    printf '# the Cloudflare token is set with certs.cloudflare.set and kept sealed in the store.\n'
    printf 'AUTOPANEL_HTTP_ADDR=%s\n' "$HTTP_ADDR"
    printf 'AUTOPANEL_HTTPS_ADDR=%s\n' "$HTTPS_ADDR"
    printf 'AUTOPANEL_ACME_CA=%s\n' "$CA"
    printf 'AUTOPANEL_ACME_EMAIL=%s\n' "$EMAIL"
    printf 'AUTOPANEL_KEYFILE=%s\n' "$KEYFILE"
    printf '#AUTOPANEL_TRUSTED_PROXIES=\n'
  } > "$ENV_FILE"
  chown root:root "$ENV_FILE"
  chmod 0600 "$ENV_FILE"
  info "wrote $ENV_FILE"
fi

# --- 3b. Podman, for the stacks ------------------------------------------------

# A stack's definition is a folder here, written by the administrator: root's alone.
install -d -m 0700 -o root -g root "$STACKS_DIR"

pkg_install() {
  if command -v apt-get >/dev/null 2>&1; then
    DEBIAN_FRONTEND=noninteractive apt-get install -y -q "$@" >/dev/null
  elif command -v dnf >/dev/null 2>&1; then
    dnf install -y -q "$@" >/dev/null
  else
    return 1
  fi
}

# ensure_podman leaves Podman ready for stacks. It is best effort: without
# Podman, or with an old one, AutoPanel runs, and a stack is refused with the
# reason.
ensure_podman() {
  installed_here=0
  if ! command -v podman >/dev/null 2>&1; then
    say "Installing Podman, which runs the stacks"
    if ! pkg_install podman; then
      warn "Podman could not be installed; install it (4.9 or newer) to run a stack"
      return 0
    fi
    installed_here=1
  fi
  v=$(podman --version 2>/dev/null | awk '{print $NF}')
  major=${v%%.*}; rest=${v#*.}; minor=${rest%%.*}
  case "$major$minor" in
    *[!0-9]*|'') warn "Podman's version could not be read ($v); stacks need 4.9 or newer" ;;
    *)
      if [ "$major" -lt 4 ] || { [ "$major" -eq 4 ] && [ "$minor" -lt 9 ]; }; then
        warn "Podman $v is older than 4.9, which stacks need; they are refused until it is upgraded"
      else
        info "Podman $v"
      fi ;;
  esac
  # Each stack's user needs a range of subordinate ids, which newuidmap maps.
  command -v newuidmap >/dev/null 2>&1 || pkg_install uidmap 2>/dev/null || pkg_install shadow-utils 2>/dev/null \
    || warn "newuidmap is missing; install the package that has it (uidmap, or shadow-utils)"
  # A system-wide Podman socket and its timers serve nobody here: each stack
  # runs under its own user. Only a Podman this run installed is AutoPanel's to
  # change: one that was there may serve someone, and is left as it is.
  if [ "$installed_here" -eq 1 ]; then
    systemctl disable --now podman.socket podman.service podman-restart.service \
      podman-auto-update.timer podman-clean-transient.service >/dev/null 2>&1 || true
  fi
}
if [ "$PODMAN" -eq 1 ]; then
  ensure_podman
else
  info "Podman was not installed (--no-podman)"
fi

# --- 3c. the firewall -------------------------------------------------------------

# The step is the binary's (--firewall-setup): it finds SSH's ports the way
# the panel's lockout guard does, allows them and the gate's, and turns the
# firewall on; any step that fails takes back what it made and leaves it off.
# Only the package is the installer's: the distribution's own manager.
firewall_step() {
  if ! command -v ufw >/dev/null 2>&1 && ! command -v firewall-cmd >/dev/null 2>&1; then
    if command -v dnf >/dev/null 2>&1; then pkg=firewalld; else pkg=ufw; fi
    say "Installing $pkg, the firewall"
    if ! pkg_install "$pkg"; then
      warn "$pkg could not be installed; no firewall was turned on"
      return 0
    fi
  fi
  say "Turning the firewall on"
  if ! "$BINARY" --firewall-setup --ports "$(port_of "$HTTP_ADDR"),$(port_of "$HTTPS_ADDR")"; then
    warn "the firewall was left off; System → Firewall turns it on once AutoPanel runs"
  fi
}
if [ "$FIREWALL" = yes ]; then
  firewall_step
fi

# --- 4. the root user and the master key -------------------------------------

as_core() {
  # The core's own environment, as root: the same paths --core uses.
  # shellcheck disable=SC1090  # the file install.sh wrote, or the operator edited
  ( set -a; . "$ENV_FILE"; set +a; exec "$@" )
}

read_passphrase() {
  # The file and the terminal were checked in the preflight.
  if [ -n "$PASSFILE" ]; then
    head -n 1 "$PASSFILE"
    return
  fi
  old=$(stty -g </dev/tty)
  trap 'stty "$old" </dev/tty' EXIT INT TERM
  printf 'Master passphrase for %s (at least 12 characters): ' "$ROOT_USER" >/dev/tty
  stty -echo </dev/tty; IFS= read -r p1 </dev/tty; stty "$old" </dev/tty; printf '\n' >/dev/tty
  printf 'Again: ' >/dev/tty
  stty -echo </dev/tty; IFS= read -r p2 </dev/tty; stty "$old" </dev/tty; printf '\n' >/dev/tty
  trap - EXIT INT TERM
  [ "$p1" = "$p2" ] || die "the passphrases differ"
  printf '%s\n' "$p1"
}

if [ -f "$KEYFILE" ]; then
  info "already initialized (keyfile $KEYFILE exists)"
else
  say "Creating the panel's $ROOT_USER user and master key"
  read_passphrase | as_core "$PREFIX_BIN/autopanel" --init --user "$ROOT_USER" \
    || die "initialization failed; nothing was started"
fi

# --- 5. the services ---------------------------------------------------------

# wait_started waits for the core's control socket and for the gate the core
# starts, and says whether both came up.
wait_started() {
  i=0
  while [ $i -lt 40 ]; do
    if [ -S "$CONTROL_SOCK" ] && systemctl is-active --quiet autopanel-gate; then
      systemctl is-active --quiet autopanel-core && return 0
    fi
    sleep 0.5
    i=$((i + 1))
  done
  return 1
}

# The new core may change the store's schema as it starts, and an older binary
# refuses a store newer than itself. keep_store copies the SQLite store as the
# stopped service left it; restore_store puts that copy back; drop_store
# forgets it once the new services have started.
PREV_STORE=$KEPT
keep_store() {
  rm -rf "$PREV_STORE"
  for f in "$STATE_DIR"/autopanel.db*; do
    if [ -f "$f" ]; then
      install -d -m 0700 "$PREV_STORE"
      cp -p "$f" "$PREV_STORE/"
    fi
  done
}
restore_store() {
  if [ -d "$PREV_STORE" ]; then
    rm -f "$STATE_DIR"/autopanel.db*
    cp -p "$PREV_STORE"/autopanel.db* "$STATE_DIR/"
    rm -rf "$PREV_STORE"
  fi
}
drop_store() { rm -rf "$PREV_STORE"; }

# put_back undoes a move from the one service that failed: the new services
# stop, the files are the service user's again, the old binary returns, and
# the one service starts as it was.
put_back() {
  warn "the new services did not start; putting the one service back"
  systemctl --no-pager status autopanel-core autopanel-gate >&2 || true
  systemctl disable --now autopanel-core >/dev/null 2>&1 || true
  systemctl stop autopanel-gate >/dev/null 2>&1 || true
  systemctl stop autopanel-site >/dev/null 2>&1 || true
  systemctl stop autopanel-drive >/dev/null 2>&1 || true
  systemctl stop autopanel-mail >/dev/null 2>&1 || true
  rm -f "$CORE_UNIT" "$GATE_UNIT" "$SITE_UNIT" "$DRIVE_UNIT" "$MAIL_UNIT"
  rm -rf "$UNIT_DIR/autopanel-core.service.d"
  restore_store
  own_by_service
  [ ! -f "$PREV_BIN" ] || mv -f "$PREV_BIN" "$PREFIX_BIN/autopanel"
  systemctl daemon-reload
  systemctl enable --now autopanel >/dev/null 2>&1 || true
  if systemctl is-active --quiet autopanel; then
    die "the move to the two services failed, and the one service is serving again; see journalctl -u autopanel-core"
  fi
  die "the move to the two services failed, and the one service did not start again; see journalctl -u autopanel"
}

if [ "$MIGRATE" -eq 1 ]; then
  say "Moving the one service to the gate and the core"
  # The gate is down from here until the core has started it.
  systemctl disable --now autopanel >/dev/null 2>&1 || true
  keep_store
  own_by_core
  systemctl enable autopanel-core >/dev/null 2>&1
  systemctl restart autopanel-core || true
  wait_started || put_back
  drop_store
  rm -f "$OLD_UNIT" "$PREV_BIN"
  rm -rf "$UNIT_DIR/autopanel.service.d"
  systemctl daemon-reload
  info "the store, the settings and the keyfile are now root's; autopanel.service is removed"
  info "autopanel-core and autopanel-gate are running"
elif [ "$TRIED" -eq 1 ]; then
  upgrade
else
  systemctl enable autopanel-core >/dev/null 2>&1
  if [ "$START" -eq 1 ]; then
    # The gate and the sites' serving process stop first, so the core starts
    # them again on the new binary. A site is down from here until then.
    systemctl stop autopanel-gate >/dev/null 2>&1 || true
    systemctl stop autopanel-site >/dev/null 2>&1 || true
    systemctl stop autopanel-mail >/dev/null 2>&1 || true
    # Before the core: an upload that is given up says so to it.
    systemctl stop autopanel-drive >/dev/null 2>&1 || true
    # The core stops before its store is copied: a copy of a store in use
    # may be half a write.
    systemctl stop autopanel-core >/dev/null 2>&1 || true
    keep_store
    systemctl restart autopanel-core
    if wait_started; then
      drop_store
      info "autopanel-core and autopanel-gate are running"
    else
      systemctl --no-pager status autopanel-core autopanel-gate || true
      [ ! -d "$PREV_STORE" ] || warn "the store as it was before this install is in $PREV_STORE: an older AutoPanel needs it, not the store this one changed"
      die "AutoPanel did not start; see journalctl -u autopanel-core -u autopanel-gate"
    fi
  fi
fi

say ""
say "Done. Next:"
info "point a name's DNS at this host, then:  sudo autopanel --ui"
info "log in as $ROOT_USER with the master passphrase; add a route in Routes, then Proxy routes"
# The env file holds the service a new install starts with. A choice made in
# the panel (Certs -> Type) is kept in the store and replaces it, so the lines
# say "starts with", which stays true on an upgrade.
case "$(sed -n 's/^AUTOPANEL_ACME_CA=//p' "$ENV_FILE" 2>/dev/null)" in
  staging)
    info "certificates start with Let's Encrypt STAGING: browsers will not trust them (test with curl -k)"
    info "when the site answers, switch to real certificates in the panel: Certs, then Type, then Production"
    ;;
  production) info "certificates start with Let's Encrypt production: real, trusted certificates" ;;
  *) info "certificates start with the directory AUTOPANEL_ACME_CA names in $ENV_FILE" ;;
esac
info "the panel's Certs menu shows the service in use, and changes it"
info "behind Cloudflare's proxy: sudo autopanel --call certs.cloudflare.set '{\"token\":\"…\"}'"
info "remove: sudo autopanel-uninstall --check"
