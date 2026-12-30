#!/usr/bin/env sh
#
# AutoPanel tunnel agent installer. Run as root on the agent's machine: the one
# at the far end of a tunnel, not the server.
#
#   sudo ./install-agent.sh panel.example.com   # first install: installs the agent, then enrols it.
#                                               # It asks for the enrolment token the panel showed.
#                                               # panel.example.com:8443 where the server's HTTPS
#                                               # port is not 443
#   sudo ./install-agent.sh                     # upgrade: replaces the binary and the unit, and
#                                               # restarts the agent if it runs. An agent that was
#                                               # stopped or disabled is left so. Keeps everything else
#
# It is run from an unpacked release (autopanel-agent-<version>-linux-<arch>.tar.gz):
# the agent and its unit are beside this script. It downloads nothing.
#
# What it does, in order:
#   1. checks that the agent beside it runs on this machine (a tarball of the
#      wrong architecture stops here, before anything is changed);
#   2. creates the system user "autopanel-agent" (no login shell, no home);
#   3. installs /usr/local/bin/autopanel-agent and its systemd unit;
#   4. creates /etc/autopanel-agent, the agent's alone (0700): its key and its
#      file go there;
#   5. asks the agent itself, as that user, whether it could run with what
#      this machine holds (autopanel-agent check): its file as it reads it, and
#      its key where the file says the key is. A file or a key that is there
#      and cannot be used stops the script here, with the agent's own words:
#      nothing is enrolled over it, and nothing is started or restarted;
#   6. with a server's name, on a machine that is not enrolled yet: enrols, as
#      that user. The agent asks for the token on the terminal, makes its key
#      here, and prints the key's fingerprint;
#   7. on a first install, once it is enrolled: enables the agent and starts
#      it. A machine that is not enrolled is left with the agent installed and
#      off, since a service with no key would only fail and be started again,
#      for ever. For the same reason an agent that does not start is stopped
#      again;
#   8. on an upgrade: the agent is left as it was. One that ran is restarted
#      on the new binary; one that was stopped stays stopped, and one that was
#      disabled stays disabled. A masked unit is not touched at all.
#
# An upgrade that does not end well leaves what was there. The binary and the
# unit before are kept until the new agent is seen running, and are put back
# when anything fails: what this run started is stopped first, and an agent
# that ran is started on them again. The agent is often the one way in to its
# machine.
#
# A unit set up to run as another user, or to read another file, is not
# replaced: the script stops before it changes anything, and says so.
#
# Run over a connection that goes through this agent's own tunnel, the script
# loses its terminal when the agent restarts. It goes on, and what it did is
# in the journal: journalctl -t autopanel-agent-install
#
# It never changes a key or a file that is there. The agent's file,
# /etc/autopanel-agent/agent.yaml, is the only list of what can be reached
# through the tunnel: the enrolment starts it with no target, and you add them.
#
# The enrolment token is read by the agent itself, from the terminal. This
# script never holds it, and it is not an argument, so it stays out of the
# shell's history and the process list.

set -eu

PREFIX_BIN=/usr/local/bin
UNIT_DIR=/etc/systemd/system
UNIT=$UNIT_DIR/autopanel-agent.service
CONF_DIR=/etc/autopanel-agent
CONF=$CONF_DIR/agent.yaml
SVC_USER=autopanel-agent
SVC=autopanel-agent.service

HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
SERVER=""
START=1

# What is said is said to a terminal that may be gone: run through the agent's
# own tunnel, this script loses its connection when the agent restarts. It
# goes on all the same, and leaves what it did in the journal.
say()  { printf '%s\n' "$*" 2>/dev/null || true; }
info() { printf '  %s\n' "$*" 2>/dev/null || true; }
# die stops the run with a message for the terminal. The journal gets WHY: a
# sentence this script wrote itself, with nothing in it that came from the
# machine. A unit's command line or the agent's own words may hold what a
# journal, and the process list a logger's argument is in, should not.
WHY=""
NOTES=0 # the journal is written to only once the script has begun on the machine
die()  {
  printf 'error: %s\n' "$*" >&2 2>/dev/null || true
  [ "$NOTES" -eq 0 ] || noted "stopped: ${WHY:-the reason was said on the terminal it was run from}"
  exit 1
}
# noted leaves a line in the journal: journalctl -t autopanel-agent-install
noted() { if command -v logger >/dev/null 2>&1; then logger -t autopanel-agent-install -- "$*" 2>/dev/null || true; fi; }
need() { command -v "$1" >/dev/null 2>&1 || die "$1 is required $2"; }

usage() {
  cat <<'USAGE'
AutoPanel tunnel agent installer

USAGE:
  sudo ./install-agent.sh [OPTIONS] [SERVER]

  SERVER      A name your AutoPanel server has a certificate for (panel.example.com),
              with its HTTPS port when that is not 443 (panel.example.com:8443).
              Given on a machine that is not enrolled yet, the agent is enrolled:
              it asks for the token the panel showed when the agent was added.
              Without it, or on a machine already enrolled, nothing is enrolled.

OPTIONS:
  --no-start  Don't start or restart the agent now. On a first install it is
              still enabled once enrolled, so it starts at the next boot; on an
              upgrade an agent that runs goes on with the version before until
              it is restarted
  -h, --help  This text
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --no-start) START=0; shift ;;
    -h|--help) usage; exit 0 ;;
    -*) usage >&2; die "no such option: $1" ;;
    *)
      [ -z "$SERVER" ] || die "one server's name, not two: $SERVER and $1"
      SERVER=$1; shift ;;
  esac
done

[ "$(id -u)" -eq 0 ] || die "run as root (sudo ./install-agent.sh)"
need systemctl "(the agent runs as a systemd service)"
[ -d /run/systemd/system ] || die "systemd is not running this machine (a container, or another init): the agent is installed as a systemd service. Nothing was changed"
need useradd "(to make the agent's user)"
need install ""
command -v runuser >/dev/null 2>&1 || command -v sudo >/dev/null 2>&1 || die "runuser or sudo is required (the agent's key is made and read as its own user)"

# A server's name is a host name, with a port when it is not 443: nothing else
# is handed to the agent as one. Each label is letters, digits and hyphens,
# and neither begins nor ends with a hyphen.
server_name() {
  host=$1
  case "$1" in
    *:*)
      host=${1%:*}
      port=${1##*:}
      case "$port" in ""|*[!0-9]*|??????*) return 1 ;; esac
      [ "$port" -ge 1 ] && [ "$port" -le 65535 ] || return 1
      ;;
  esac
  case "$host" in
    ""|*[!A-Za-z0-9.-]*|.*|*.|*..*|-*|*-|*.-*|*-.*) return 1 ;;
  esac
}
[ -z "$SERVER" ] || server_name "$SERVER" || die "not a host name, or a host name and a port: $SERVER"

BINARY=$HERE/autopanel-agent
UNIT_SRC=$HERE/autopanel-agent.service
[ -f "$BINARY" ] || die "no autopanel-agent beside this script: run it from an unpacked release"
[ -f "$UNIT_SRC" ] || die "no autopanel-agent.service beside this script: run it from an unpacked release"

# 1. Before anything is changed: the agent beside this script runs here.
VERSION=$("$BINARY" version 2>/dev/null) || die "the autopanel-agent beside this script does not run on this machine ($(uname -m)): is the tarball for another architecture?"
[ -n "$VERSION" ] || die "the autopanel-agent beside this script reports no version"
# The version as the journal is given it: the letters a version has, and no more.
VERSION_NOTED=$(printf '%s' "$VERSION" | tr -cd 'A-Za-z0-9.+_-' | cut -c1-40)
NOTES=1

# Run a command as the agent's user. The key and the file must be that user's:
# made by root, the agent could not read its own key.
as_agent() {
  if command -v runuser >/dev/null 2>&1; then
    runuser -u "$SVC_USER" -- "$@"
  else
    sudo -u "$SVC_USER" -- "$@"
  fi
}

# Whether the agent could run here is the agent's to say, as its own user: it
# reads its file, finds its key where the file says (which need not be beside
# it), and looks at both as it does when it starts. Its status is 0 when it
# could run, 3 when this machine is not enrolled, and anything else when what
# is there cannot be used; SAID is what it said.
agent_check() {
  CHECKED=0
  SAID=$(as_agent "$PREFIX_BIN/autopanel-agent" check 2>&1) || CHECKED=$?
}

BIN=$PREFIX_BIN/autopanel-agent

# What is here before anything is changed.
#   HAD_UNIT   the agent's unit is known to systemd: this run is an upgrade
#   WAS_ACTIVE it runs; WAS_ENABLED it starts at boot
HAD_UNIT=0
systemctl cat "$SVC" >/dev/null 2>&1 && HAD_UNIT=1
ENABLEMENT=$(systemctl is-enabled "$SVC" 2>/dev/null || true)
case "$ENABLEMENT" in
  masked|masked-runtime)
    WHY="the unit is masked: nothing was changed"
    die "the agent's unit is masked, which only an administrator does: it is not touched. Nothing was changed. To upgrade: systemctl unmask $SVC, then run this again" ;;
esac
WAS_ENABLED=0
case "$ENABLEMENT" in enabled|enabled-runtime) WAS_ENABLED=1 ;; esac
WAS_ACTIVE=0
systemctl is-active --quiet "$SVC" 2>/dev/null && WAS_ACTIVE=1
DROPINS=$(systemctl show -p DropInPaths --value "$SVC" 2>/dev/null || true)
ENROLLED_NOW=0

# A unit its administrator changed to run as another user, or to read another
# file, is not this script's to replace: the new unit would run the agent as
# the stock user with the stock file, and the agent set up otherwise could not
# start, now or at the next boot. Asked of systemd, which answers the unit as
# it is in effect, drop-ins and all; and before anything is changed, whether
# the agent runs or not.
if [ "$HAD_UNIT" -eq 1 ]; then
  # A unit file changed on disk that systemd has not read yet is its
  # administrator's work in progress: systemd still answers the unit as it
  # was, so the questions below would be answered of the old one, and the
  # file would be written over with the change in it lost.
  if [ "$(systemctl show -p NeedDaemonReload --value "$SVC" 2>/dev/null || true)" = yes ]; then
    WHY="the unit was changed on disk and systemd has not read it: nothing was changed. Run systemctl daemon-reload, then the installer again"
    die "the agent's unit was changed on disk and systemd has not read it yet. Nothing was changed. Run systemctl daemon-reload (and restart the agent for the change to take effect), then run this again"
  fi
  OLD_USER=$(systemctl show -p User --value "$SVC" 2>/dev/null || true)
  OLD_START=$(systemctl show -p ExecStart --value "$SVC" 2>/dev/null | sed -n 's/.*argv\[\]=\(.*\) ; ignore_errors=.*/\1/p')
  if [ "$OLD_USER" != "$SVC_USER" ] || [ "$OLD_START" != "$BIN run" ]; then
    WHY="the unit was set up otherwise than this script sets one up (another user, or another command): nothing was changed. To upgrade by hand: install the new autopanel-agent as $BIN, then systemctl restart $SVC"
    die "this machine's agent was set up otherwise than this script sets one up: it runs as '${OLD_USER:-root}', by '${OLD_START:-a command that could not be read}'${DROPINS:+, with $DROPINS}. Replacing its unit would lose that. Nothing was changed. To upgrade it by hand: install -m 0755 $BINARY $BIN, then systemctl restart $SVC"
  fi
fi

# What was installed before is kept until this run has ended well, and put
# back when it has not: the binary, the unit, and an agent that ran, running.
KEPT_BIN=""
KEPT_UNIT=""
MADE_UNIT=0
DONE=0
PUT_BACK=""
# TOUCHED: this run has asked systemd to start or restart the agent. From then
# on, what runs is the new agent or systemd's next try of it, never the one
# that ran before.
TOUCHED=0
put_back() {
  [ -n "$KEPT_BIN" ] || [ -n "$KEPT_UNIT" ] || [ "$MADE_UNIT" -eq 1 ] || return 0
  # Begun, the way back is not stopped halfway: between its stop and its
  # start the machine has no agent.
  trap '' INT TERM
  # The new agent, and the try systemd would make of it in a few seconds, are
  # ended first: a unit that reads "active" a moment later would otherwise be
  # taken for the agent that ran, while it is the new one on the old files.
  if [ "$TOUCHED" -eq 1 ]; then
    systemctl stop "$SVC" >/dev/null 2>&1 || true
  fi
  # A file that cannot be put back does not end the way back. This runs as the
  # script ends, under set -e: a mv that failed (a file system gone read-only,
  # a file made immovable) would end the run here, after the stop and before
  # the start, with nothing said, and the machine would have no agent. What
  # could not be put back is said, with where the file that was here is, and
  # the start below is still tried.
  NOT_BACK=""
  if [ -n "$KEPT_BIN" ]; then
    mv -f "$KEPT_BIN" "$BIN" 2>/dev/null || NOT_BACK="$NOT_BACK $BIN (what was here is $KEPT_BIN)"
    KEPT_BIN=""
  fi
  if [ -n "$KEPT_UNIT" ]; then
    mv -f "$KEPT_UNIT" "$UNIT" 2>/dev/null || NOT_BACK="$NOT_BACK $UNIT (what was here is $KEPT_UNIT)"
    KEPT_UNIT=""
  elif [ "$MADE_UNIT" -eq 1 ]; then
    # the unit that was there is another file, and is the one again
    rm -f "$UNIT" 2>/dev/null || NOT_BACK="$NOT_BACK $UNIT (new with this run, and still there)"
  fi
  MADE_UNIT=0
  systemctl daemon-reload >/dev/null 2>&1 || true
  if [ -z "$NOT_BACK" ]; then
    PUT_BACK="The agent and the unit that were here before this run were put back."
  else
    PUT_BACK="NOT ALL THAT WAS HERE BEFORE THIS RUN COULD BE PUT BACK:$NOT_BACK."
  fi
  # An agent that ran and was never touched still runs what it started from.
  # One this run restarted is started again on what was put back, and seen to
  # stay up.
  if [ "$WAS_ACTIVE" -eq 1 ] && [ "$TOUCHED" -eq 1 ]; then
    if systemctl start "$SVC" >/dev/null 2>&1 && running; then
      if [ -z "$NOT_BACK" ]; then
        PUT_BACK="$PUT_BACK The agent that ran is running again."
      else
        PUT_BACK="$PUT_BACK An agent is running, on the files as they are now: see which before you trust it."
      fi
    else
      PUT_BACK="$PUT_BACK THE AGENT THAT RAN IS NOT RUNNING NOW: it did not stay up on what was put back. To start it: systemctl start $SVC. Why it did not: journalctl -u $SVC"
    fi
  fi
}
# Whatever ends this run early, a failed command of its own too, ends here.
on_exit() {
  status=$?
  if [ "$DONE" -eq 1 ]; then
    rm -f "$KEPT_BIN" "$KEPT_UNIT" 2>/dev/null || true
    return 0
  fi
  if [ "$HAD_UNIT" -eq 1 ]; then
    put_back
    if [ -n "$PUT_BACK" ]; then
      printf '%s\n' "$PUT_BACK" >&2 2>/dev/null || true
      noted "$PUT_BACK"
    fi
  fi
  exit "$status"
}
trap on_exit EXIT
# A terminal that goes away does not end the run, nor does a reader that
# stops reading: the agent's restart may be what took them. An interrupt
# ends it through the way back above.
trap '' HUP PIPE
trap 'exit 130' INT TERM

# running reports whether the agent is still up a moment after it was started:
# one that starts and ends at once is not a start.
running() {
  started=$(systemctl show -p MainPID --value "$SVC" 2>/dev/null || true)
  sleep 2
  systemctl is-active --quiet "$SVC" 2>/dev/null || return 1
  # The same process: one that ended and was started again by systemd reads
  # "active" too.
  [ -n "$started" ] && [ "$started" != 0 ] && [ "$(systemctl show -p MainPID --value "$SVC" 2>/dev/null || true)" = "$started" ]
}

# On a first install, an agent that does not start is not left to be started
# again and again: it is stopped, and enabled only if it was before this run.
not_started() {
  systemctl stop "$SVC" >/dev/null 2>&1 || true
  [ "$WAS_ENABLED" -eq 1 ] || systemctl disable "$SVC" >/dev/null 2>&1 || true
  WHY="the agent did not start, and is left stopped: journalctl -u $SVC"
  die "the agent did not start, and is left stopped: journalctl -u $SVC"
}

say "AutoPanel tunnel agent $VERSION"

# 2. The user, with a group of its name.
if id "$SVC_USER" >/dev/null 2>&1; then
  info "user $SVC_USER: there already"
else
  useradd --system --user-group --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin "$SVC_USER"
  info "user $SVC_USER: made"
fi

# 3. The binary and the unit. Each is put beside the old one and moved over
# it, so an agent that runs keeps the file it started from until it is
# restarted, and nothing reads half a file. What was there is kept first.
if [ "$HAD_UNIT" -eq 1 ]; then
  if [ -f "$BIN" ]; then cp -p "$BIN" "$BIN.before"; KEPT_BIN=$BIN.before; fi
  if [ -e "$UNIT" ] || [ -L "$UNIT" ]; then
    cp -pP "$UNIT" "$UNIT.before"; KEPT_UNIT=$UNIT.before # a link is kept as the link it is
  else
    MADE_UNIT=1 # the unit that is known is another file: this one is taken away again
  fi
fi
install -m 0755 "$BINARY" "$BIN.new"
mv -f "$BIN.new" "$BIN"
install -m 0644 "$UNIT_SRC" "$UNIT.new"
mv -f "$UNIT.new" "$UNIT"
systemctl daemon-reload
info "installed $BIN and $UNIT"

# 4. The folder. On a first install it is made the agent's alone. On an
# upgrade it is left as it is, its owner and its mode too: they are what the
# agent that runs was set up with.
if [ "$HAD_UNIT" -eq 0 ] || [ ! -d "$CONF_DIR" ]; then
  install -d -m 0700 -o "$SVC_USER" -g "$SVC_USER" "$CONF_DIR"
fi

# 5. What this machine holds, as the agent finds it. Something there that
# cannot be used is not enrolled over, and nothing is started with it.
agent_check
case "$CHECKED" in
  0) ENROLLED=1 ;;
  3) ENROLLED=0 ;;
  *)
    WHY="the agent cannot run with what is in $CONF_DIR: nothing was started or restarted. It says why when asked: sudo -u $SVC_USER autopanel-agent check"
    die "the agent cannot run with what is in $CONF_DIR. Nothing was started or restarted. It says: $SAID" ;;
esac
# An agent that runs has a key. One that runs while the agent, asked as the
# unit beside this script would ask it, finds none, was set up to read another
# file or to run as another user: this script would leave it unable to start.
if [ "$WAS_ACTIVE" -eq 1 ] && [ "$ENROLLED" -eq 0 ]; then
  WHY="the agent runs, and asked as the new unit would ask it, it finds no key in $CONF_DIR: its unit was set up otherwise. This script cannot upgrade it"
  die "the agent runs here, and asked as the new unit would ask it, it finds no key in $CONF_DIR: its unit was changed to use another file or another user (${DROPINS:-no drop-in is listed; the unit itself was edited}). This script cannot upgrade it. Install $BINARY and compare the unit by hand"
fi

# 6. The enrolment.
if [ "$ENROLLED" -eq 1 ]; then
  if [ -n "$SERVER" ]; then
    info "this machine is enrolled already: it is not enrolled again"
    info "to enrol it again with a new token: sudo -u $SVC_USER autopanel-agent enroll $SERVER"
  fi
elif [ -n "$SERVER" ]; then
  say ""
  say "Enrolling with $SERVER. Paste the token the panel showed (Routes > Tunnels, Add):"
  if ! as_agent "$BIN" enroll "$SERVER"; then
    say ""
    WHY="the enrolment did not finish: this machine is not enrolled"
    die "the enrolment did not finish, and this machine is not enrolled. A token works once: if it was refused, add the agent in the panel again for a new one. Then run this again"
  fi
  ENROLLED_NOW=1
  agent_check
  if [ "$CHECKED" -ne 0 ]; then
    WHY="enrolled, and the agent cannot run with what is in $CONF_DIR: it was not started. It says why when asked: sudo -u $SVC_USER autopanel-agent check"
    die "enrolled, and the agent cannot run with what is in $CONF_DIR. It was not started. It says: $SAID"
  fi
  ENROLLED=1
else
  info "not enrolled: run this again with your server's name, or"
  info "  sudo -u $SVC_USER autopanel-agent enroll panel.example.com"
fi

# 7 and 8. The unit asks the same check before each start, where its own
# limits hold (a key under /home is out of the service's reach, and only the
# unit finds that): a start that cannot work is refused here, and not found in
# the journal afterwards.
if [ "$ENROLLED" -eq 0 ]; then
  info "left off: it has no key until it is enrolled. Once it is: systemctl enable --now $SVC"
else
  WHY="the key's fingerprint could not be read: nothing was started or restarted"
  FINGERPRINT=$(as_agent "$BIN" fingerprint) || die "the key's fingerprint could not be read. Nothing was started or restarted"
  WHY=""
  if [ "$HAD_UNIT" -eq 1 ] && [ "$ENROLLED_NOW" -eq 0 ]; then
    # An upgrade: the agent is left as the administrator had it.
    if [ "$WAS_ACTIVE" -eq 1 ] && [ "$START" -eq 1 ]; then
      TOUCHED=1
      if ! { systemctl restart "$SVC" && running; }; then
        WHY="the new agent did not start"
        die "the new agent did not start"
      fi
      info "restarted"
    elif [ "$WAS_ACTIVE" -eq 1 ]; then
      info "not restarted (--no-start): it runs the version before until it is restarted"
    elif [ "$WAS_ENABLED" -eq 1 ]; then
      info "left stopped, as it was. It is enabled, and starts at the next boot. Now: systemctl start $SVC"
    else
      info "left stopped and disabled, as it was. To run it: systemctl enable --now $SVC"
    fi
  else
    # A first install, or a machine enrolled just now.
    WHY="the unit could not be enabled"
    ENABLED=$(systemctl enable "$SVC" 2>&1) || die "could not enable $SVC: $ENABLED"
    WHY=""
    if [ "$START" -eq 0 ]; then
      info "enabled, and not started (--no-start)"
    else
      TOUCHED=1
      if ! { systemctl restart "$SVC" && running; }; then
        not_started
      fi
      info "started"
    fi
  fi
fi
DONE=1
if [ "$HAD_UNIT" -eq 1 ]; then
  noted "the agent is $VERSION_NOTED now; it $(systemctl is-active "$SVC" 2>/dev/null || true), $(systemctl is-enabled "$SVC" 2>/dev/null || true)"
else
  noted "the agent $VERSION_NOTED was installed; it $(systemctl is-active "$SVC" 2>/dev/null || true), $(systemctl is-enabled "$SVC" 2>/dev/null || true)"
fi

say ""
if [ "$ENROLLED" -eq 1 ]; then
  # The enrolment has just printed the fingerprint; any other run prints it here.
  if [ "$ENROLLED_NOW" -eq 0 ]; then
    say "The key's fingerprint, to compare with the one the panel lists for this agent"
    say "before you route anything to it:"
    info "$FINGERPRINT"
    say ""
  fi
  say "What can be reached through the tunnel is what $CONF lists, and"
  say "nothing else. After you change it: systemctl restart $SVC"
fi
