#!/bin/sh
# open-sds F-1 boot anchor  (B1) — the dumb, dependency-free, NEVER-OTA'd anchor.
# ---------------------------------------------------------------------------
# Runs as root from the USB stick at boot, as a descendant of the boot process
# that already holds the inherited /dev/Gpmc (+ /dev/fpga_key) fd. Its ONLY
# jobs, in this exact order:
#
#   1. Set up environment / paths.
#   2. Run an optional `commands` file from the stick if present — a
#      network-independent root exec fallback (B7 tier c).
#   3. Launch the agent in a respawn loop so it can never stay dead (B3), with
#      A/B self-update + crash-loop revert.
#
# All remote access and control is through the agent + the host `otactl` tool
# (NATS, plus a local TCP control listener). There is NO shell service on the
# device. Recovery of last resort is the external mains power-cycle (otactl
# power, via the Shelly plug), not any on-device login.
#
# Contract: touches only the USB stick and RAM; never writes the instrument
# NAND. This file is the anchor — the OTA path must NEVER modify it (G5). The
# agent inherits fds from THIS shell, so this shell must never close them.
#
# Everything is overridable by env so the off-device harness can drive it with
# stubs (agent, commands) and assert ordering deterministically.

# --- 1. environment: LOCATE THE PAYLOAD -------------------------------------
# The stick lives at the vendor's FIXED U-disk mountpoint, which is also where
# the payload (ota/agent.env, ota/agent.A) resides. This is authoritative even
# when the firmware runs a COPY of this script from RAM — in which case $0's
# directory is NOT the stick, so we must NOT derive the stick from dirname("$0")
# (that was a regression from the proven original). OTA_USB overrides for the
# off-device harness. Kept to plain POSIX idioms for busybox ash.
_selfdir=$(dirname "$0" 2>/dev/null)
find_usb() {
    [ -n "$OTA_USB" ] && { echo "$OTA_USB"; return; }
    # First candidate that actually carries the payload; the fixed vendor mount
    # is tried FIRST because that is the known-good location.
    for _c in /usr/bin/siglent/usr/media/U-disk0 "$_selfdir" \
              /mnt/udisk /mnt/usb0 /mnt/usb /media/usb /media/U-disk0; do
        [ -n "$_c" ] && [ -f "$_c/ota/agent.env" ] && { echo "$_c"; return; }
    done
    echo /usr/bin/siglent/usr/media/U-disk0
}
USB=$(find_usb)

# --- 0. ONE AT A TIME -------------------------------------------------------
# The firmware's hook, `otactl launch` or a stick put back can start this script
# while an agent loop runs. Two loops would start two agents, and the one without
# the control port would look like a bad slot. So before anything is touched: a
# directory in RAM (mkdir makes it or fails, in one step) that holds who has it.
LOCK="${OTA_LOCK:-/dev/open-sds-startup.lock}"
ident() {   # $1 = pid: what tells it from a later process of that number; empty = it has ended
    { read -r _st < "/proc/$1/stat"; } 2>/dev/null || return 0
    set -- ${_st##*) }
    [ "$1" = Z ] || echo "${20} $(cat /proc/sys/kernel/random/boot_id 2>/dev/null)"
}
hold_lock() {   # $1 = pid of the holder
    { echo "$1 $(ident "$1")" > "$LOCK/holder.tmp"; } 2>/dev/null && mv -f "$LOCK/holder.tmp" "$LOCK/holder" 2>/dev/null
}
take_lock() {   # fails when another run holds it
    _n=0; _t=0
    while ! mkdir "$LOCK" 2>/dev/null; do
        if [ ! -d "$LOCK" ]; then
            # No place for one: a second loop is the lesser evil than no agent.
            mkdir "$LOCK.$$" 2>/dev/null || return 0
            rmdir "$LOCK.$$"
            # It was given back just now; or a file has its name, for good.
            _t=$((_t + 1)); [ "$_t" -lt 10 ] || return 0
            continue
        fi
        _h=$(cat "$LOCK/holder" 2>/dev/null); _p=${_h%% *}
        if [ -n "$_p" ]; then
            _i=$(ident "$_p")
            [ -n "$_i" ] && [ "$_h" = "$_p $_i" ] && return 1
        elif [ "$_n" -lt 10 ]; then
            _n=$((_n + 1)); sleep 1; continue   # its holder is about to write
        fi
        # Left by a loop that has ended. Moved aside first and looked at again: of
        # two scripts that find it one must not take away the other's new one.
        if ! mv "$LOCK" "$LOCK.$$" 2>/dev/null; then
            _t=$((_t + 1)); [ "$_t" -lt 10 ] || return 0
            continue
        fi
        if [ "$(cat "$LOCK.$$/holder" 2>/dev/null)" = "$_h" ]; then
            rm -rf "$LOCK.$$"
        else
            mv "$LOCK.$$" "$LOCK"
        fi
    done
    hold_lock $$
    # Slow to write, this one may have been taken for a lock left behind.
    _h=$(cat "$LOCK/holder" 2>/dev/null); _p=${_h%% *}
    [ -z "$_p" ] || [ "$_p" = $$ ]
}
if ! take_lock; then
    echo "startup.sh: an agent loop already runs (pid $_p): nothing started"
    { echo "$(date +%s 2>/dev/null || echo 0) second-start refused: loop pid $_p runs" \
        >> "${OTA_BOOT_LOG:-${OTA_DIR:-$USB/ota}/logs/boot.log}"; } 2>/dev/null
    exit 1
fi

# The stick can come up (or flake to) read-only (vfat errors=remount-ro under
# write load, or after a power-cut fsck). Remount it rw UP FRONT so the marker,
# logging, and the agent's slot writes work at all — otherwise every write here
# fails silently and it looks like the script never ran. Device node is
# /dev/sda1 on this unit. Harmless if already rw or not the USB. (From the
# proven original anchor.)
case "$USB" in /usr/bin/siglent/usr/media/U-disk0)
  mount -o remount,rw "$USB" 2>/dev/null || mount -o remount,rw /dev/sda1 "$USB" 2>/dev/null ;;
esac

OTA_DIR="${OTA_DIR:-$USB/ota}"
mkdir -p "$OTA_DIR/logs" 2>/dev/null

# --- EARLY EXECUTION MARKER ----------------------------------------------
# Plain guarded appends proving the firmware ran us and how it invoked us, to
# the stick root, the ota dir, and /tmp — so at least one survives however and
# wherever the vendor runs the script. Guarded with [ -d ] so a missing dir is
# silent, never a noisy redirect error.
_mk="startup reached $(date 2>/dev/null || echo '?') arg0=$0 pid=$$ ppid=${PPID:-?} uid=$(id -u 2>/dev/null) selfdir=$_selfdir USB=$USB"
_mkp="parent=$(cat /proc/${PPID:-0}/comm 2>/dev/null) cmd=$(tr '\0' ' ' < /proc/${PPID:-0}/cmdline 2>/dev/null)"
for _mdir in "$USB" "$OTA_DIR" /tmp; do
    [ -d "$_mdir" ] || continue
    echo "$_mk"  >> "$_mdir/BOOT_MARKER.txt" 2>/dev/null
    echo "$_mkp" >> "$_mdir/BOOT_MARKER.txt" 2>/dev/null
done

LOG="${OTA_BOOT_LOG:-$OTA_DIR/logs/boot.log}"
AGENTLOG="${OTA_AGENT_LOG:-$(dirname "$LOG")/agent.log}"  # agent+app stdout (same dir as boot.log)
COMMANDS="${OTA_COMMANDS:-$USB/commands}"
COMMANDS_MAX="${OTA_COMMANDS_MAX:-120}"   # seconds the commands file may run
RESPAWN="${OTA_RESPAWN:-1}"
RUNS_LIMIT="${OTA_AGENT_RUNS:-}"   # empty = forever (production); N = bounded (tests)
LOG_MAX="${OTA_LOG_MAX:-1048576}"  # rotate a log once it passes this many bytes (1 MiB)

# --- agent A/B self-update (B7) ---------------------------------------------
# The agent itself is A/B'd so a bad agent update auto-recovers, with the USB
# anchor as the ultimate backstop. Two binaries, an active pointer, and a
# confirmed pointer (last slot that ran stably). A freshly-activated agent that
# crash-loops (< STABLE seconds, MAXFAILS times) is reverted to the confirmed
# slot. OTA_AGENT (if set) is a legacy alias for the A-slot binary (tests).
AGENT_A="${OTA_AGENT_A:-${OTA_AGENT:-$OTA_DIR/agent.A}}"
AGENT_B="${OTA_AGENT_B:-$OTA_DIR/agent.B}"
ACTIVE_FILE="${OTA_AGENT_ACTIVE:-$OTA_DIR/agent.active}"
CONFIRMED_FILE="${OTA_AGENT_CONFIRMED:-$OTA_DIR/agent.confirmed}"
AGENT_STABLE="${OTA_AGENT_STABLE:-30}"   # seconds up => this agent slot is good
AGENT_MAXFAILS="${OTA_AGENT_MAXFAILS:-3}"

mkdir -p "$(dirname "$LOG")" 2>/dev/null

# --- agent runtime config ---------------------------------------------------
# Sensible device defaults; override per-deployment by editing $OTA_DIR/agent.env
# (NOT this anchor) with OTA_NATS=, OTA_DEVICE_ID=, etc. The agent reads these
# from the environment (see ota/cmd/agent + internal/config).
OTA_SLOT_ROOT="${OTA_SLOT_ROOT:-$USB/agent-slots}"
OTA_HEALTH_DIR="${OTA_HEALTH_DIR:-/dev}"
# Read in a subshell first: a syntax error (or an exit) in the file would end
# this script before the agent starts, and with it all remote access.
env_ok=ok
if [ -f "$OTA_DIR/agent.env" ]; then
    env_ok=$( { . "$OTA_DIR/agent.env"; } >/dev/null 2>&1; echo ok )
    [ "$env_ok" = ok ] && . "$OTA_DIR/agent.env"
fi
# Path + identity contract handed to the agent (it derives the rest from these).
export OTA_USB OTA_DIR OTA_SLOT_ROOT OTA_HEALTH_DIR
export OTA_NATS OTA_DEVICE_ID OTA_HB_INTERVAL OTA_HEALTH_TIMEOUT OTA_LISTEN
export OTA_NKEY OTA_CA OTA_CREDS   # agent auth (else the agent's NATS TLS has no CA)
export OTA_GPMC OTA_FPGA_KEY OTA_WD_DEV OTA_WD_PET
export OTA_STABLE OTA_MAXFAILS OTA_APP_GRACE OTA_AUTO_TAKEOVER OTA_TAKEOVER_DELAY OTA_FACTORY_NAMES
# Keep the anchor's slot-file paths and the agent's config in agreement.
export OTA_AGENT_A="$AGENT_A" OTA_AGENT_B="$AGENT_B"
export OTA_AGENT_ACTIVE="$ACTIVE_FILE" OTA_AGENT_CONFIRMED="$CONFIRMED_FILE"

log() { echo "$(date +%s 2>/dev/null || echo 0) $*" >> "$LOG" 2>/dev/null; }

[ "$env_ok" = ok ] || log "agent.env has an error: left out, the defaults hold"

# Rotate a log file to .1 once it exceeds LOG_MAX bytes (FAT stick: no logrotate).
rotate_log() {
    _lf="$1"
    [ -f "$_lf" ] || return 0
    _sz=$(wc -c < "$_lf" 2>/dev/null || echo 0)
    [ "$_sz" -gt "$LOG_MAX" ] 2>/dev/null && mv -f "$_lf" "$_lf.1" 2>/dev/null
}

# --- 2. optional commands file (network-independent root fallback) ----------
if [ -f "$COMMANDS" ]; then
    log "commands-run"
    # With a time limit: a file that hangs must not keep the agent from starting.
    _out=$LOG
    ( : >>"$_out" ) 2>/dev/null || _out=/dev/null   # a read-only stick
    sh "$COMMANDS" >>"$_out" 2>&1 &
    _cmds=$!
    # Counted here, a second at a time: one long sleep would outlive the commands
    # with /dev/Gpmc open, and the agent would take it for the factory app.
    _i=0
    while [ "$_i" -lt "$COMMANDS_MAX" ] && kill -0 "$_cmds" 2>/dev/null; do
        sleep 1; _i=$((_i + 1))
    done
    kill "$_cmds" 2>/dev/null && log "commands-stopped after ${COMMANDS_MAX}s"
    wait "$_cmds" 2>/dev/null
    log "commands-done"
fi

# --- 3. agent respawn loop (with A/B confirm + revert) ----------------------
# The agent supervises the app (health-confirm/rollback); this loop keeps the
# agent itself alive AND auto-reverts a bad agent update. Backgrounded so boot
# never blocks; reparents to init.
agent_slot_path() {   # $1 = A|B -> binary path
    case "$1" in B) echo "$AGENT_B" ;; *) echo "$AGENT_A" ;; esac
}

read_slot() {   # read a pointer file, echo A|B, default $2
    _v=$(cat "$1" 2>/dev/null)
    case "$_v" in A|B) echo "$_v" ;; *) echo "$2" ;; esac
}

uptime_s() {   # whole seconds since power-on: a clock set meanwhile does not move it
    { read -r _up _ < /proc/uptime; } 2>/dev/null && echo "${_up%%.*}" || date +%s 2>/dev/null || echo 0
}

write_slot() {   # $1 = pointer file, $2 = A|B: on the stick before it is in place, and read back there
    # The copy is read too: a full stick can take the file and not its text.
    { printf '%s\n' "$2" > "$1.tmp"; } 2>/dev/null && sync &&
        [ "$(read_slot "$1.tmp" '')" = "$2" ] && mv -f "$1.tmp" "$1" 2>/dev/null && sync
    rm -f "$1.tmp" 2>/dev/null
    [ "$(read_slot "$1" '')" = "$2" ] && return 0
    log "agent-pointer-not-written $1 $2"
    return 1
}

revert_over() {   # when an agent ends: the revert is over once the pointer file is right again
    [ -n "$revert" ] || return 0
    if [ -n "$updated" ] || [ "$(read_slot "$ACTIVE_FILE" A)" != "$held" ]; then
        revert=""   # written since by an update, or by hand
    elif write_slot "$ACTIVE_FILE" "$revert"; then
        log "agent-revert-stored $revert"
        revert=""
    else
        held=$(read_slot "$ACTIVE_FILE" A)
    fi
}

agent_loop() {
    # Default confirmed to A (the factory-installed slot) when no confirmed
    # pointer has been persisted yet — never to the active slot, so a
    # hand-activated-but-unproven B still has a real revert target.
    confirmed=$(read_slot "$CONFIRMED_FILE" A)
    prev_active=""
    fails=0
    runs=0
    revert=""   # the slot reverted to while the stick took no write of it, and
    held=""     # what the pointer file said after: it keeps the bad slot
    while :; do
        # Re-read the active pointer EVERY iteration: an agent self-update
        # (agent.update) flips ACTIVE_FILE and exits, and the loop must pick up
        # the new slot on the next spawn rather than caching the old one.
        active=$(read_slot "$ACTIVE_FILE" A)
        if [ -n "$revert" ] && [ "$active" = "$held" ]; then
            active=$revert
        else
            revert=""
        fi
        if [ "$active" != "$prev_active" ] && [ -n "$prev_active" ]; then
            log "agent-active-changed $prev_active -> $active"
            fails=0   # a deliberate switch: give the new slot a clean count
        fi
        prev_active=$active

        bin=$(agent_slot_path "$active")
        log "agent-start slot=$active"
        rotate_log "$AGENTLOG"
        rotate_log "$LOG"
        # Clear any stale intent marker so only THIS run's exit is classified.
        # One that cannot be removed (a read-only stick) says nothing.
        rm -f "$OTA_DIR/agent.intent" "$OTA_DIR/agent.updated" 2>/dev/null
        stale_intent=""; [ -f "$OTA_DIR/agent.intent" ] && stale_intent=1
        stale_updated=""; [ -f "$OTA_DIR/agent.updated" ] && stale_updated=1
        start=$(uptime_s)
        rc=""
        if [ -x "$bin" ]; then
            # Captures agent + app logs. A log that cannot be opened (a
            # read-only stick) must not keep the agent from starting.
            out=$AGENTLOG
            ( : >>"$out" ) 2>/dev/null || out=/dev/null
            "$bin" >>"$out" 2>&1
            rc=$?
        else
            log "agent-missing $bin"   # broken/absent agent:
        fi
        end=$(uptime_s)
        dur=$((end - start))

        # A deliberate agent exit (agent.restart / agent.update) drops an
        # intent marker; treat it as a neutral respawn, never a crash — so
        # restarting a freshly-activated-but-unproven slot cannot spuriously
        # revert it.
        intent=""
        if [ -z "$stale_intent" ] && [ -f "$OTA_DIR/agent.intent" ]; then
            intent=$(cat "$OTA_DIR/agent.intent" 2>/dev/null)
            [ -n "$intent" ] || intent=unnamed   # a full stick took the file, not its text
            rm -f "$OTA_DIR/agent.intent" 2>/dev/null
        fi
        # An update leaves agent.updated beside its pointer; older agents leave
        # only the intent.
        updated=""
        [ -z "$stale_updated" ] && [ -f "$OTA_DIR/agent.updated" ] && updated=1
        [ "$intent" = update ] && updated=1
        revert_over

        if [ "$rc" = 75 ]; then
            # Another program has the control port, as a rule an agent that this
            # loop did not start. The slot is not to blame, nor proven good.
            log "agent-port-taken slot=$active"
        elif [ -x "$bin" ] && [ "$dur" -ge "$AGENT_STABLE" ]; then
            # ran long enough -> this agent slot is trustworthy, however the run
            # ended: a deliberate exit may be an update that has overwritten
            # the slot confirmed before. Persist the confirmed pointer whenever
            # the on-disk value doesn't already record this slot (so the FIRST
            # stable run of the default slot writes it too — an absent file must
            # not masquerade as confirmed).
            [ -n "$intent" ] && log "agent-intent $intent slot=$active"
            confirmed=$active
            if [ "$(read_slot "$CONFIRMED_FILE" '')" != "$active" ]; then
                write_slot "$CONFIRMED_FILE" "$active" && log "agent-confirmed slot=$active"
            fi
            fails=0
        elif [ -n "$intent" ]; then
            log "agent-intent $intent slot=$active"
            fails=0
        else
            fails=$((fails + 1))
            log "agent-fastexit slot=$active $fails/$AGENT_MAXFAILS"
            # Go back to the confirmed slot; when that one is the failure (its
            # file damaged, a bad update over it), try the other, and so on in
            # turn: some agent is worth more than none.
            to=$confirmed
            if [ "$active" = "$confirmed" ]; then
                case "$active" in A) to=B ;; *) to=A ;; esac
            fi
            if [ "$fails" -ge "$AGENT_MAXFAILS" ] && [ -x "$(agent_slot_path "$to")" ]; then
                log "agent-revert $active -> $to"
                revert=""
                if ! write_slot "$ACTIVE_FILE" "$to"; then
                    revert=$to
                    held=$(read_slot "$ACTIVE_FILE" A)
                fi
                prev_active=$to   # we made this change; don't re-trip the switch reset
                fails=0
            fi
        fi

        runs=$((runs + 1))
        if [ -n "$RUNS_LIMIT" ] && [ "$runs" -ge "$RUNS_LIMIT" ]; then
            rm -rf "$LOCK"
            log "agent-loop-stop"
            break
        fi
        sleep "$RESPAWN"
    done
}

( agent_loop & hold_lock $! )   # from here on the loop holds the lock
log "boot-done"
