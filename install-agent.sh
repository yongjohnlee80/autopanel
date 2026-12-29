#!/usr/bin/env sh
#
# AutoPanel tunnel agent installer. Run as root on the agent's machine: the one
# at the far end of a tunnel, not the server.
#
#   sudo ./install-agent.sh panel.example.com   # first install: installs the agent, then enrols it.
#                                               # It asks for the enrolment token the panel showed
#   sudo ./install-agent.sh                     # upgrade: replaces the binary and the unit, and
#                                               # restarts the agent if it runs. Keeps everything else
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
#   5. with a server's name, on a machine that has no key yet: enrols, as that
#      user. The agent asks for the token on the terminal, makes its key here,
#      and prints the key's fingerprint;
#   6. once it is enrolled: enables the agent and starts it. A machine that is
#      not enrolled is left with the agent installed and off, since a service
#      with no key would only fail and be started again, for ever.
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
KEY=$CONF_DIR/agent.key
SVC_USER=autopanel-agent
SVC=autopanel-agent.service

HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
SERVER=""
START=1

say()  { printf '%s\n' "$*"; }
info() { printf '  %s\n' "$*"; }
die()  { printf 'error: %s\n' "$*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "$1 is required $2"; }

usage() {
  cat <<'USAGE'
AutoPanel tunnel agent installer

USAGE:
  sudo ./install-agent.sh [OPTIONS] [SERVER]

  SERVER      A name your AutoPanel server has a certificate for (panel.example.com).
              Given on a machine that is not enrolled yet, the agent is enrolled:
              it asks for the token the panel showed when the agent was added.
              Without it, or on a machine already enrolled, nothing is enrolled.

OPTIONS:
  --no-start  Install (and enrol), but don't start the agent now. Once enrolled it
              is still enabled, so it starts at the next boot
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
need useradd "(to make the agent's user)"
need install ""

# A server's name is a host name: nothing else is handed to the agent as one.
case "$SERVER" in
  "") ;;
  *[!A-Za-z0-9.-]*|.*|*.|-*) die "not a host name: $SERVER" ;;
esac

BINARY=$HERE/autopanel-agent
UNIT_SRC=$HERE/autopanel-agent.service
[ -f "$BINARY" ] || die "no autopanel-agent beside this script: run it from an unpacked release"
[ -f "$UNIT_SRC" ] || die "no autopanel-agent.service beside this script: run it from an unpacked release"

# 1. Before anything is changed: the agent beside this script runs here.
VERSION=$("$BINARY" version 2>/dev/null) || die "the autopanel-agent beside this script does not run on this machine ($(uname -m)): is the tarball for another architecture?"
[ -n "$VERSION" ] || die "the autopanel-agent beside this script reports no version"

# Run a command as the agent's user. The key and the file must be that user's:
# made by root, the agent could not read its own key.
as_agent() {
  if command -v runuser >/dev/null 2>&1; then
    runuser -u "$SVC_USER" -- "$@"
  elif command -v sudo >/dev/null 2>&1; then
    sudo -u "$SVC_USER" -- "$@"
  else
    die "runuser or sudo is required (to enrol as $SVC_USER)"
  fi
}

WAS_ACTIVE=0
systemctl is-active --quiet "$SVC" 2>/dev/null && WAS_ACTIVE=1
HAD_KEY=0
[ -e "$KEY" ] && HAD_KEY=1
ENROLLED_NOW=0

say "AutoPanel tunnel agent $VERSION"

# 2. The user.
if id "$SVC_USER" >/dev/null 2>&1; then
  info "user $SVC_USER: there already"
else
  useradd --system --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin "$SVC_USER"
  info "user $SVC_USER: made"
fi

# 3. The binary and the unit. The binary is put beside the old one and moved
# over it, so an agent that runs keeps the file it started from until it is
# restarted.
install -m 0755 "$BINARY" "$PREFIX_BIN/autopanel-agent.new"
mv -f "$PREFIX_BIN/autopanel-agent.new" "$PREFIX_BIN/autopanel-agent"
install -m 0644 "$UNIT_SRC" "$UNIT"
systemctl daemon-reload
info "installed $PREFIX_BIN/autopanel-agent and $UNIT"

# 4. The folder. One that is there keeps what it holds; its owner and mode are
# set again, since the agent refuses a key that others can read.
install -d -m 0700 -o "$SVC_USER" -g "$SVC_USER" "$CONF_DIR"

# 5. The enrolment.
if [ "$HAD_KEY" -eq 1 ]; then
  if [ -n "$SERVER" ]; then
    info "this machine has a key already ($KEY): it is not enrolled again"
    info "to enrol it again with a new token: sudo -u $SVC_USER autopanel-agent enroll $SERVER"
  fi
elif [ -n "$SERVER" ]; then
  say ""
  say "Enrolling with $SERVER. Paste the token the panel showed (Routes > Tunnels, Add):"
  if ! as_agent "$PREFIX_BIN/autopanel-agent" enroll "$SERVER"; then
    say ""
    die "the enrolment did not finish. The agent is installed and not enrolled. A token works once: if it was refused, add the agent in the panel again for a new one. Then run this again"
  fi
  ENROLLED_NOW=1
else
  info "not enrolled: run this again with your server's name, or"
  info "  sudo -u $SVC_USER autopanel-agent enroll panel.example.com"
fi

# 6. Enabled and started, once there is a key to start with.
if [ ! -e "$KEY" ]; then
  info "left off: it has no key until it is enrolled. Once it is: systemctl enable --now $SVC"
else
  systemctl enable "$SVC" >/dev/null 2>&1 || die "could not enable $SVC"
  if [ "$START" -eq 0 ]; then
    info "enabled, and left stopped (--no-start)"
  elif [ "$WAS_ACTIVE" -eq 1 ]; then
    systemctl restart "$SVC" || die "the agent did not restart: journalctl -u $SVC"
    info "restarted"
  else
    systemctl start "$SVC" || die "the agent did not start: journalctl -u $SVC"
    info "started"
  fi
fi

say ""
if [ -e "$KEY" ]; then
  # The enrolment has just printed the fingerprint; any other run prints it here.
  if [ "$ENROLLED_NOW" -eq 0 ]; then
    say "The key's fingerprint, to compare with the one the panel lists for this agent"
    say "before you route anything to it:"
    as_agent "$PREFIX_BIN/autopanel-agent" fingerprint | sed 's/^/  /'
    say ""
  fi
  say "What can be reached through the tunnel is what $CONF lists, and"
  say "nothing else. After you change it: systemctl restart $SVC"
fi
