// ENGMODEL-OWNER-UNIT: FU-OTA-BOOT

package boot

// These tests drive the real startup.sh with stub agents and a stub commands
// file via env overrides, then assert on the boot log — the same contract the
// device relies on. They run under /bin/sh to stay POSIX (the device uses
// busybox ash). The agent loop is bounded with OTA_AGENT_RUNS so each test
// terminates.

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TRLC-LINKS: REQ-SDS-030, REQ-SDS-176
func scriptPath(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs("startup.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("startup.sh not found: %v", err)
	}
	return p
}

// run executes startup.sh with env and returns the boot log after the agent
// loop has finished (RUNS_LIMIT bounds it). Because the loop is backgrounded
// with `( agent_loop & )`, we poll the log for the terminal marker.
// TRLC-LINKS: REQ-SDS-030, REQ-SDS-176
func run(t *testing.T, env map[string]string, wantMarker string, timeout time.Duration) (bootLog, agentLog string) {
	t.Helper()
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	bootLogPath := filepath.Join(logDir, "boot.log")
	agentLogPath := filepath.Join(logDir, "agent.log")

	base := map[string]string{
		"OTA_USB":          dir,
		"OTA_DIR":          filepath.Join(dir, "ota"),
		"OTA_BOOT_LOG":     bootLogPath,
		"OTA_LOCK":         filepath.Join(dir, "lock"),
		"OTA_RESPAWN":      "0", // don't sleep between respawns
		"OTA_AGENT_STABLE": "1",
	}
	maps.Copy(base, env)
	bootLogPath = base["OTA_BOOT_LOG"]
	// OTA_DIR must exist for pointer files unless the test overrides paths.
	_ = os.MkdirAll(base["OTA_DIR"], 0o755)

	cmd := exec.CommandContext(t.Context(), "/bin/sh", scriptPath(t))
	cmd.Env = os.Environ()
	for k, v := range base {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("startup.sh failed: %v\n%s", err, out)
	}

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(bootLogPath)
		if strings.Contains(string(b), wantMarker) {
			a, _ := os.ReadFile(agentLogPath)
			return string(b), string(a)
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, _ := os.ReadFile(bootLogPath)
	t.Fatalf("marker %q not seen within %s; boot.log:\n%s", wantMarker, timeout, b)
	return "", ""
}

// writeStub writes an executable shell stub.
// TRLC-LINKS: REQ-SDS-030, REQ-SDS-176
func writeStub(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// TRLC-LINKS: REQ-SDS-030, REQ-SDS-176
func TestRespawnLoopBounded(t *testing.T) {
	dir := t.TempDir()
	otaDir := filepath.Join(dir, "ota")
	agentA := filepath.Join(otaDir, "agent.A")
	writeStub(t, agentA, `echo "hi from A" ; exit 0`) // fast exit

	boot, agent := run(t, map[string]string{
		"OTA_USB":        dir,
		"OTA_DIR":        otaDir,
		"OTA_AGENT_A":    agentA,
		"OTA_AGENT_RUNS": "3",
		// whole-second timing: a fast exit over a second boundary must not
		// count as a stable run (see TestCrashLoopRevertsToConfirmed)
		"OTA_AGENT_STABLE": "3600",
	}, "agent-loop-stop", 5*time.Second)

	if got := strings.Count(boot, "agent-start slot=A"); got != 3 {
		t.Errorf("expected 3 agent starts, got %d\n%s", got, boot)
	}
	if !strings.Contains(agent, "hi from A") {
		t.Errorf("agent stdout not captured to agent.log:\n%s", agent)
	}
	if !strings.Contains(boot, "agent-fastexit") {
		t.Errorf("fast exit not detected:\n%s", boot)
	}
}

// TRLC-LINKS: REQ-SDS-030, REQ-SDS-176
func TestConfirmStableSlot(t *testing.T) {
	dir := t.TempDir()
	otaDir := filepath.Join(dir, "ota")
	agentA := filepath.Join(otaDir, "agent.A")
	// Runs longer than STABLE(=1s) so the slot gets confirmed, then exits.
	writeStub(t, agentA, `sleep 2 ; exit 0`)

	boot, _ := run(t, map[string]string{
		"OTA_USB":          dir,
		"OTA_DIR":          otaDir,
		"OTA_AGENT_A":      agentA,
		"OTA_AGENT_RUNS":   "1",
		"OTA_AGENT_STABLE": "1",
	}, "agent-loop-stop", 8*time.Second)

	if !strings.Contains(boot, "agent-confirmed slot=A") {
		t.Errorf("stable slot A not confirmed:\n%s", boot)
	}
	confirmed, _ := os.ReadFile(filepath.Join(otaDir, "agent.confirmed"))
	if strings.TrimSpace(string(confirmed)) != "A" {
		t.Errorf("confirmed file = %q, want A", confirmed)
	}
}

// TRLC-LINKS: REQ-SDS-030, REQ-SDS-176
func TestAgentSelfUpdateActivatesNewSlot(t *testing.T) {
	dir := t.TempDir()
	otaDir := filepath.Join(dir, "ota")
	activeFile := filepath.Join(otaDir, "agent.active")
	agentA := filepath.Join(otaDir, "agent.A")
	agentB := filepath.Join(otaDir, "agent.B")
	// A simulates agent.update: writes B to the active pointer, then exits.
	writeStub(t, agentA, `echo A-ran ; printf 'B\n' > "`+activeFile+`" ; exit 0`)
	writeStub(t, agentB, `echo B-ran ; exit 0`)

	boot, agent := run(t, map[string]string{
		"OTA_USB":          dir,
		"OTA_DIR":          otaDir,
		"OTA_AGENT_A":      agentA,
		"OTA_AGENT_B":      agentB,
		"OTA_AGENT_ACTIVE": activeFile,
		"OTA_AGENT_RUNS":   "3",
	}, "agent-loop-stop", 5*time.Second)

	if !strings.Contains(boot, "agent-active-changed A -> B") {
		t.Errorf("loop did not pick up the flipped active pointer:\n%s", boot)
	}
	if !strings.Contains(boot, "agent-start slot=B") {
		t.Errorf("slot B never launched after self-update:\n%s", boot)
	}
	if !strings.Contains(agent, "B-ran") {
		t.Errorf("new slot binary never ran:\n%s", agent)
	}
}

// TRLC-LINKS: REQ-SDS-030, REQ-SDS-176
func TestCrashLoopRevertsToConfirmed(t *testing.T) {
	dir := t.TempDir()
	otaDir := filepath.Join(dir, "ota")
	activeFile := filepath.Join(otaDir, "agent.active")
	confirmedFile := filepath.Join(otaDir, "agent.confirmed")
	agentA := filepath.Join(otaDir, "agent.A")
	agentB := filepath.Join(otaDir, "agent.B")
	writeStub(t, agentA, `echo A-good ; exit 0`)
	writeStub(t, agentB, `echo B-bad ; exit 1`) // always crashes fast

	// Start with B active but A confirmed (a bad B was just pushed).
	if err := os.MkdirAll(otaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(activeFile, []byte("B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(confirmedFile, []byte("A\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	boot, _ := run(t, map[string]string{
		"OTA_USB":             dir,
		"OTA_DIR":             otaDir,
		"OTA_AGENT_A":         agentA,
		"OTA_AGENT_B":         agentB,
		"OTA_AGENT_ACTIVE":    activeFile,
		"OTA_AGENT_CONFIRMED": confirmedFile,
		"OTA_AGENT_MAXFAILS":  "3",
		// one less than A's own fast exits would need to go back to B
		"OTA_AGENT_RUNS": "5",
		// The loop times a run with whole seconds of date +%s, so a crash
		// that straddles a second boundary lasts "1 s". With the default
		// test STABLE of 1 s that run would count as stable (confirming B
		// and clearing the fail count); an hour keeps every crash a crash.
		"OTA_AGENT_STABLE": "3600",
	}, "agent-loop-stop", 6*time.Second)

	if !strings.Contains(boot, "agent-revert B -> A") {
		t.Errorf("no revert after crash loop:\n%s", boot)
	}
	if !strings.Contains(boot, "agent-start slot=A") {
		t.Errorf("did not fall back to confirmed slot A:\n%s", boot)
	}
	active, _ := os.ReadFile(activeFile)
	if strings.TrimSpace(string(active)) != "A" {
		t.Errorf("active pointer = %q after revert, want A", active)
	}
}

// TRLC-LINKS: REQ-SDS-030, REQ-SDS-176
func TestIntentMarkerIsNeutralNoRevert(t *testing.T) {
	// A freshly-activated slot B that exits fast but drops an intent marker
	// each time (a deliberate agent.restart) must NOT be reverted to confirmed
	// A, even past MAXFAILS.
	dir := t.TempDir()
	otaDir := filepath.Join(dir, "ota")
	activeFile := filepath.Join(otaDir, "agent.active")
	confirmedFile := filepath.Join(otaDir, "agent.confirmed")
	agentB := filepath.Join(otaDir, "agent.B")
	if err := os.MkdirAll(otaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// B drops the intent marker (deliberate restart) then exits fast.
	writeStub(t, agentB, `printf 'restart\n' > "`+filepath.Join(otaDir, "agent.intent")+`" ; exit 0`)
	if err := os.WriteFile(activeFile, []byte("B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(confirmedFile, []byte("A\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	boot, _ := run(t, map[string]string{
		"OTA_USB":             dir,
		"OTA_DIR":             otaDir,
		"OTA_AGENT_B":         agentB,
		"OTA_AGENT_ACTIVE":    activeFile,
		"OTA_AGENT_CONFIRMED": confirmedFile,
		"OTA_AGENT_MAXFAILS":  "3",
		"OTA_AGENT_RUNS":      "5",
	}, "agent-loop-stop", 6*time.Second)

	if strings.Contains(boot, "agent-revert") {
		t.Errorf("deliberate restarts must not revert the slot:\n%s", boot)
	}
	if !strings.Contains(boot, "agent-intent restart") {
		t.Errorf("intent marker not recognized:\n%s", boot)
	}
	active, _ := os.ReadFile(activeFile)
	if strings.TrimSpace(string(active)) != "B" {
		t.Errorf("active = %q, want B preserved", active)
	}
}

// TRLC-LINKS: REQ-SDS-030
func TestCommandsFileRuns(t *testing.T) {
	dir := t.TempDir()
	otaDir := filepath.Join(dir, "ota")
	agentA := filepath.Join(otaDir, "agent.A")
	writeStub(t, agentA, `exit 0`)
	marker := filepath.Join(dir, "commands-ran")
	writeStub(t, filepath.Join(dir, "commands"), `touch "`+marker+`"`)

	run(t, map[string]string{
		"OTA_USB":        dir,
		"OTA_DIR":        otaDir,
		"OTA_AGENT_A":    agentA,
		"OTA_AGENT_RUNS": "1",
	}, "boot-done", 5*time.Second)

	if _, err := os.Stat(marker); err != nil {
		t.Errorf("commands file did not run: %v", err)
	}
}

// A run is timed by the time since power-on: the clock set forward while a
// crashing agent runs does not confirm it.
// TRLC-LINKS: REQ-SDS-176
func TestAClockStepConfirmsNothing(t *testing.T) {
	dir := t.TempDir()
	otaDir, bin := filepath.Join(dir, "ota"), filepath.Join(dir, "bin")
	agentB := filepath.Join(otaDir, "agent.B")
	// Every look at the clock is a day after the last.
	writeStub(t, filepath.Join(bin, "date"), `n=$(cat "`+dir+`/n" 2>/dev/null || echo 0); n=$((n + 86400)); echo $n > "`+dir+`/n"; echo $n`)
	writeStub(t, filepath.Join(otaDir, "agent.A"), `exit 0`)
	writeStub(t, agentB, `exit 1`)
	for f, v := range map[string]string{"agent.active": "B\n", "agent.confirmed": "A\n"} {
		if err := os.WriteFile(filepath.Join(otaDir, f), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	boot, _ := run(t, map[string]string{
		"PATH":             bin + ":" + os.Getenv("PATH"),
		"OTA_USB":          dir,
		"OTA_DIR":          otaDir,
		"OTA_AGENT_RUNS":   "4",
		"OTA_AGENT_STABLE": "3600",
	}, "agent-loop-stop", 6*time.Second)
	if strings.Contains(boot, "agent-confirmed") || !strings.Contains(boot, "agent-revert B -> A") {
		t.Errorf("a crashing agent under a clock that jumps:\n%s", boot)
	}
}

// A mistake in agent.env or a commands file that hangs costs its own effect,
// not the agent and with it the remote access that could mend it.
// TRLC-LINKS: REQ-SDS-030
func TestABrokenEnvOrCommandsFileStillStartsTheAgent(t *testing.T) {
	for _, c := range []struct{ name, env, commands, log, id string }{
		{name: "syntax error", env: "OTA_DEVICE_ID=mine\nif then (\n", log: "agent.env has an error"},
		{name: "exit", env: "OTA_DEVICE_ID=mine\nexit 0\n", log: "agent.env has an error"},
		{name: "a last line that is false", env: "OTA_DEVICE_ID=mine\n[ -n \"$NOTHING\" ] && OTA_LISTEN=:1\n", id: "mine"},
		{name: "hanging commands", env: "OTA_DEVICE_ID=mine\n", commands: "exec sleep 600", log: "commands-stopped after 1s", id: "mine"},
	} {
		dir := t.TempDir()
		otaDir := filepath.Join(dir, "ota")
		writeStub(t, filepath.Join(otaDir, "agent.A"), `echo "id=$OTA_DEVICE_ID."`)
		if err := os.WriteFile(filepath.Join(otaDir, "agent.env"), []byte(c.env), 0o644); err != nil {
			t.Fatal(err)
		}
		if c.commands != "" {
			writeStub(t, filepath.Join(dir, "commands"), c.commands)
		}
		boot, agent := run(t, map[string]string{
			"OTA_USB": dir, "OTA_DIR": otaDir, "OTA_AGENT_RUNS": "1", "OTA_COMMANDS_MAX": "1",
		}, "agent-loop-stop", 5*time.Second)
		if !strings.Contains(boot, c.log) || !strings.Contains(agent, "id="+c.id+".") {
			t.Errorf("%s: agent said %q, want id %q; boot.log:\n%s", c.name, agent, c.id, boot)
		}
	}
}

// When the confirmed agent itself will not run (its file damaged or gone, or
// a bad update over it) the other slot is tried, and the two in turn: a
// scope without an agent has no remote access. A stick that takes no write
// does not stop that.
// TRLC-LINKS: REQ-SDS-176
func TestABrokenConfirmedAgentGivesWayToTheOther(t *testing.T) {
	for _, c := range []struct {
		name, agentA, agentB string // "" : the file is missing
		readOnly             bool
		want                 []string // the slots started, in order
	}{
		{name: "damaged", agentA: `exit 1`, agentB: `exit 0`, want: []string{"A", "A", "B", "B", "A"}},
		{name: "missing", agentB: `exit 0`, want: []string{"A", "A", "B", "B"}},
		{name: "no other", agentA: `exit 1`, want: []string{"A", "A", "A", "A", "A"}},
		{name: "read-only stick", agentA: `exit 1`, agentB: `exit 0`, readOnly: true, want: []string{"A", "A", "B", "B", "A"}},
	} {
		dir := t.TempDir()
		otaDir := filepath.Join(dir, "ota")
		env := map[string]string{
			"OTA_USB": dir, "OTA_DIR": otaDir, "OTA_AGENT_RUNS": "5",
			"OTA_AGENT_MAXFAILS": "2", "OTA_AGENT_STABLE": "3600",
		}
		for slot, body := range map[string]string{"A": c.agentA, "B": c.agentB} {
			if body != "" {
				writeStub(t, filepath.Join(otaDir, "agent."+slot), body)
			}
		}
		if c.readOnly { // the pointers' directory is missing: every write of them fails
			env["OTA_AGENT_ACTIVE"] = filepath.Join(dir, "gone", "agent.active")
			env["OTA_AGENT_CONFIRMED"] = filepath.Join(dir, "gone", "agent.confirmed")
		}
		boot, _ := run(t, env, "agent-loop-stop", 6*time.Second)
		var got []string
		for line := range strings.Lines(boot) {
			if _, slot, ok := strings.Cut(strings.TrimSpace(line), "agent-start slot="); ok {
				got = append(got, slot)
			}
		}
		if len(got) < len(c.want) || !slices.Equal(got[:len(c.want)], c.want) {
			t.Errorf("%s: started %v, want %v\n%s", c.name, got, c.want, boot)
		}
	}
}

// An update sent by an agent that has run long enough confirms that agent,
// whatever marker it leaves: the update has overwritten the slot confirmed
// before, and a bad new agent there goes back to the one that ran.
// TRLC-LINKS: REQ-SDS-176
func TestAnUpdateFromAProvenAgentConfirmsIt(t *testing.T) {
	dir := t.TempDir()
	otaDir := filepath.Join(dir, "ota")
	agentA, active := filepath.Join(otaDir, "agent.A"), filepath.Join(otaDir, "agent.active")
	// B runs, then puts a bad agent into A and leaves as agent.update does.
	writeStub(t, filepath.Join(otaDir, "agent.B"), `[ -f "`+dir+`/once" ] && exit 0
touch "`+dir+`/once"; sleep 2
printf '#!/bin/sh\nexit 1\n' > "`+agentA+`"; chmod 755 "`+agentA+`"
echo A > "`+active+`"; echo update > "`+filepath.Join(otaDir, "agent.intent")+`"`)
	for f, v := range map[string]string{"agent.active": "B\n", "agent.confirmed": "A\n"} {
		if err := os.WriteFile(filepath.Join(otaDir, f), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	boot, _ := run(t, map[string]string{
		"OTA_USB": dir, "OTA_DIR": otaDir, "OTA_AGENT_RUNS": "5", "OTA_AGENT_STABLE": "2",
	}, "agent-loop-stop", 10*time.Second)
	if !strings.Contains(boot, "agent-confirmed slot=B") || !strings.Contains(boot, "agent-revert A -> B") {
		t.Errorf("a bad second update:\n%s", boot)
	}
}

// Going back on a stick that took no write is remembered until the stick can
// be written again, not until power-on: an update sent then is started,
// although the pointer reads the same as when the agent was given up.
// TRLC-LINKS: REQ-SDS-176
func TestAnUpdateAfterAReadOnlyRevertIsStarted(t *testing.T) {
	dir := t.TempDir()
	otaDir := filepath.Join(dir, "ota")
	ptrs := filepath.Join(dir, "gone") // missing at first: every write of a pointer fails
	agentA := filepath.Join(otaDir, "agent.A")
	writeStub(t, agentA, "exit 1")
	// B takes over; in its third run the stick is writable again and a good
	// agent is sent, which goes into A.
	writeStub(t, filepath.Join(otaDir, "agent.B"), `echo x >> "`+dir+`/runs"
[ "$(wc -l < "`+dir+`/runs")" -eq 3 ] || { echo restart > "`+otaDir+`/agent.intent"; exit 0; }
printf '#!/bin/sh\necho new agent\nsleep 1\n' > "`+agentA+`.new"; chmod 755 "`+agentA+`.new"; mv "`+agentA+`.new" "`+agentA+`"
mkdir "`+ptrs+`"; echo A > "`+ptrs+`/agent.active"; echo update > "`+otaDir+`/agent.intent"`)
	boot, agentLog := run(t, map[string]string{
		"OTA_USB": dir, "OTA_DIR": otaDir, "OTA_AGENT_RUNS": "6", "OTA_AGENT_MAXFAILS": "2", "OTA_AGENT_STABLE": "3600",
		"OTA_AGENT_ACTIVE": filepath.Join(ptrs, "agent.active"), "OTA_AGENT_CONFIRMED": filepath.Join(ptrs, "agent.confirmed"),
	}, "agent-loop-stop", 10*time.Second)
	if got := strings.Count(boot, "agent-start slot=B"); got != 3 {
		t.Errorf("B started %d times, want 3: kept while the stick takes no write, given up for the update", got)
	}
	if !strings.Contains(agentLog, "new agent") {
		t.Errorf("the new agent never ran:\n%s", boot)
	}
}

// The stick tree make dist lays out carries all four pointer files, as
// mkstick.sh's does: without agent-slots/confirmed nothing says which app a
// failing update goes back to.
// TRLC-LINKS: REQ-SDS-176
func TestTheDistTreeHasItsPointers(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("no make")
	}
	dist := filepath.Join(t.TempDir(), "dist")
	writeStub(t, filepath.Join(dist, "agent-arm"), "exit 0")
	// -o: the programs are not built for this
	cmd := exec.CommandContext(t.Context(), "make", "-C", "..", "-o", "agent", "-o", "otactl", "dist", "DIST="+dist)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("make dist: %v\n%s", err, out)
	}
	for _, f := range []string{"ota/agent.active", "ota/agent.confirmed", "agent-slots/active", "agent-slots/confirmed"} {
		if b, _ := os.ReadFile(filepath.Join(dist, "stick", f)); string(b) != "A\n" {
			t.Errorf("%s holds %q, want A", f, b)
		}
	}
}

// started lists the slots a boot log says were started, in order.
// TRLC-LINKS: REQ-SDS-176
func started(boot string) []string {
	var got []string
	for line := range strings.Lines(boot) {
		if _, slot, ok := strings.Cut(strings.TrimSpace(line), "agent-start slot="); ok {
			got = append(got, slot)
		}
	}
	return got
}

// The agent that took over from a bad one on a stick that takes no write
// stays: when it ends the bad one is not started again, although the pointer
// file still names it, and the pointer is put right as soon as the stick
// takes it. A full stick is the hard case: it takes an empty file.
// TRLC-LINKS: REQ-SDS-176
func TestTheRevertHoldsUntilThePointerIsStored(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through a read-only directory")
	}
	for _, c := range []struct{ name, block, free string }{
		// every write of the pointer fails
		{name: "read-only", block: `chmod 555 "$P"`, free: `chmod 755 "$P"`},
		// the file can be made and not filled
		{name: "full", block: `ln -sf /dev/full "$P/agent.active.tmp"; ln -sf /dev/full "$P/agent.confirmed.tmp"`, free: `rm -f "$P"/*.tmp`},
	} {
		for _, mended := range []bool{false, true} {
			dir := t.TempDir()
			otaDir, ptrs := filepath.Join(dir, "ota"), filepath.Join(dir, "ptrs")
			if err := os.MkdirAll(ptrs, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(ptrs, 0o755) })
			for f, v := range map[string]string{"agent.active": "B\n", "agent.confirmed": "A\n"} {
				if err := os.WriteFile(filepath.Join(ptrs, f), []byte(v), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			writeStub(t, filepath.Join(otaDir, "agent.B"), `P="`+ptrs+`"; `+c.block+`; exit 1`)
			// A is ended on purpose each time; in its second run the stick may be
			// writable again.
			then := c.block
			if mended {
				then = c.free
			}
			writeStub(t, filepath.Join(otaDir, "agent.A"), `P="`+ptrs+`"; echo x >> "`+dir+`/runs"
if [ "$(wc -l < "`+dir+`/runs")" -ge 2 ]; then `+then+`; else `+c.block+`; fi
echo restart > "`+otaDir+`/agent.intent"`)
			boot, _ := run(t, map[string]string{
				"OTA_USB": dir, "OTA_DIR": otaDir, "OTA_AGENT_RUNS": "6", "OTA_AGENT_MAXFAILS": "2", "OTA_AGENT_STABLE": "3600",
				"OTA_AGENT_ACTIVE": filepath.Join(ptrs, "agent.active"), "OTA_AGENT_CONFIRMED": filepath.Join(ptrs, "agent.confirmed"),
			}, "agent-loop-stop", 60*time.Second)
			if got, want := started(boot), []string{"B", "B", "A", "A", "A", "A"}; !slices.Equal(got, want) {
				t.Errorf("%s, mended %v: started %v, want %v", c.name, mended, got, want)
			}
			want := "B"
			if mended {
				want = "A"
			}
			if b, _ := os.ReadFile(filepath.Join(ptrs, "agent.active")); strings.TrimSpace(string(b)) != want {
				t.Errorf("%s, mended %v: the pointer holds %q, want %s\n%s", c.name, mended, b, want, boot)
			}
		}
	}
}

// An update from an agent that has run for a while leaves agent.updated and no
// intent: after a revert that was not stored the new agent is started,
// although the pointer reads the same as before.
// TRLC-LINKS: REQ-SDS-176
func TestAnUpdateMarkerEndsTheRevert(t *testing.T) {
	dir := t.TempDir()
	otaDir, ptrs := filepath.Join(dir, "ota"), filepath.Join(dir, "gone")
	agentA := filepath.Join(otaDir, "agent.A")
	writeStub(t, agentA, "exit 1")
	writeStub(t, filepath.Join(otaDir, "agent.B"), `sleep 3
printf '#!/bin/sh\necho new agent\n' > "`+agentA+`.new"; chmod 755 "`+agentA+`.new"; mv "`+agentA+`.new" "`+agentA+`"
mkdir -p "`+ptrs+`"; echo A > "`+ptrs+`/agent.active"; echo A > "`+otaDir+`/agent.updated"`)
	boot, agentLog := run(t, map[string]string{
		"OTA_USB": dir, "OTA_DIR": otaDir, "OTA_AGENT_RUNS": "4", "OTA_AGENT_MAXFAILS": "2", "OTA_AGENT_STABLE": "2",
		"OTA_AGENT_ACTIVE": filepath.Join(ptrs, "agent.active"), "OTA_AGENT_CONFIRMED": filepath.Join(ptrs, "agent.confirmed"),
	}, "agent-loop-stop", 60*time.Second)
	if !strings.Contains(agentLog, "new agent") || !strings.Contains(boot, "agent-confirmed slot=B") {
		t.Errorf("the new agent did not run:\n%s", boot)
	}
}

// On a read-only stick the logs cannot be opened: the commands file and the
// agent run all the same, as the agent is the way to mend it.
// TRLC-LINKS: REQ-SDS-030
func TestAReadOnlyLogDoesNotStopTheAgent(t *testing.T) {
	dir := t.TempDir()
	otaDir := filepath.Join(dir, "ota")
	writeStub(t, filepath.Join(otaDir, "agent.A"), `echo x >> "`+dir+`/agent-ran"; exit 0`)
	writeStub(t, filepath.Join(dir, "commands"), `echo x >> "`+dir+`/commands-ran"`)
	run(t, map[string]string{
		"OTA_USB": dir, "OTA_DIR": otaDir, "OTA_AGENT_RUNS": "1", "OTA_AGENT_LOG": filepath.Join(dir, "gone", "agent.log"),
	}, "agent-loop-stop", 10*time.Second)
	if _, err := os.Stat(filepath.Join(dir, "agent-ran")); err != nil {
		t.Error("the agent was not started")
	}
	// The boot log itself out of reach: only what ran can tell.
	cmd := exec.CommandContext(t.Context(), "/bin/sh", scriptPath(t))
	cmd.Env = append(os.Environ(), "OTA_USB="+dir, "OTA_DIR="+otaDir, "OTA_AGENT_RUNS=1", "OTA_BOOT_LOG=/dev/null/boot.log", "OTA_LOCK="+dir+"/lock")
	_ = cmd.Run() // its status is that of the last line, a log line that is lost
	twice := func() bool {
		a, _ := os.ReadFile(filepath.Join(dir, "agent-ran"))
		c, _ := os.ReadFile(filepath.Join(dir, "commands-ran"))
		return strings.Count(string(a), "x\n") == 2 && strings.Count(string(c), "x\n") == 2
	}
	for end := time.Now().Add(10 * time.Second); !twice() && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	if !twice() {
		t.Error("without a boot log the commands file or the agent did not run")
	}
}

// The intent marker counts for the run that left it: one that a read-only
// stick keeps does not excuse a crash loop, and one that a full stick left
// empty still says that the exit was meant.
// TRLC-LINKS: REQ-SDS-176
func TestTheIntentMarkerOnABadStick(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through a read-only directory")
	}
	for _, c := range []struct {
		name, agentB string
		kept         bool
		want         []string
	}{
		{name: "kept", agentB: "exit 1", kept: true, want: []string{"B", "B", "A", "A"}},
		{name: "empty", agentB: `: > "$OTA_DIR/agent.intent"`, want: []string{"B", "B", "B", "B"}},
	} {
		dir := t.TempDir()
		otaDir := filepath.Join(dir, "ota")
		writeStub(t, filepath.Join(otaDir, "agent.A"), "exit 0")
		writeStub(t, filepath.Join(otaDir, "agent.B"), c.agentB)
		files := map[string]string{"agent.active": "B\n", "agent.confirmed": "A\n"}
		if c.kept {
			files["agent.intent"] = "restart\n"
		}
		for f, v := range files {
			if err := os.WriteFile(filepath.Join(otaDir, f), []byte(v), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if c.kept {
			if err := os.Chmod(otaDir, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(otaDir, 0o755) })
		}
		boot, _ := run(t, map[string]string{
			"OTA_USB": dir, "OTA_DIR": otaDir, "OTA_AGENT_RUNS": "4", "OTA_AGENT_MAXFAILS": "2", "OTA_AGENT_STABLE": "3600",
		}, "agent-loop-stop", 10*time.Second)
		if got := started(boot); !slices.Equal(got, c.want) {
			t.Errorf("%s: started %v, want %v\n%s", c.name, got, c.want, boot)
		}
	}
}

// The boot log is kept short like the agent's: a loop of short agent runs
// writes several lines for each.
// TRLC-LINKS: REQ-SDS-176
func TestTheBootLogStaysShort(t *testing.T) {
	dir := t.TempDir()
	agentA := filepath.Join(dir, "ota", "agent.A")
	writeStub(t, agentA, "exit 0")
	run(t, map[string]string{
		"OTA_USB": dir, "OTA_DIR": filepath.Join(dir, "ota"), "OTA_AGENT_A": agentA,
		"OTA_BOOT_LOG": filepath.Join(dir, "logs", "boot.log"), "OTA_LOG_MAX": "100",
		"OTA_AGENT_RUNS": "8", "OTA_AGENT_STABLE": "3600",
	}, "agent-loop-stop", 60*time.Second)
	for _, f := range []string{"boot.log", "boot.log.1"} {
		if fi, err := os.Stat(filepath.Join(dir, "logs", f)); err != nil || fi.Size() > 300 {
			t.Errorf("%s: %v, %v", f, fi, err)
		}
	}
}

// The stick's files are written without their owner: FAT keeps none, and cp
// fails over it as root. The cp of this test refuses to preserve anything.
// TRLC-LINKS: REQ-SDS-176
func TestTheStickIsWrittenWithoutOwners(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("no make")
	}
	dir := t.TempDir()
	dist, bin, mnt := filepath.Join(dir, "dist"), filepath.Join(dir, "bin"), filepath.Join(dir, "mnt")
	writeStub(t, filepath.Join(dist, "agent-arm"), "exit 0")
	cmd := exec.CommandContext(t.Context(), "make", "-C", "..", "-o", "agent", "-o", "otactl", "dist", "DIST="+dist)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("make dist: %v\n%s", err, out)
	}
	cp, err := exec.LookPath("cp")
	if err != nil {
		t.Fatal(err)
	}
	writeStub(t, filepath.Join(bin, "cp"), `case "$1" in -*[ap]*) echo "cp: failed to preserve ownership" >&2; exit 1 ;; esac; exec `+cp+` "$@"`)
	if err := os.MkdirAll(mnt, 0o750); err != nil {
		t.Fatal(err)
	}
	cmd = exec.CommandContext(t.Context(), "/bin/sh", "-c", `. ../mkstick.sh > /dev/null; tree=$1 appbin=$1/ota/agent.A; write_files "$2"; verify "$2"`,
		"../mkstick.sh", filepath.Join(dist, "stick"), mnt)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// twoStarts lays out a stick with the same stub in both agent slots, and returns a start of the script on it.
// TRLC-LINKS: REQ-SDS-176
func twoStarts(t *testing.T, agentA string, env ...string) (dir string, start func() *exec.Cmd) {
	t.Helper()
	dir = t.TempDir()
	writeStub(t, filepath.Join(dir, "ota", "agent.A"), agentA)
	writeStub(t, filepath.Join(dir, "ota", "agent.B"), agentA)
	return dir, func() *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", scriptPath(t))
		cmd.Env = append(append(os.Environ(), "OTA_USB="+dir, "OTA_DIR="+dir+"/ota", "OTA_LOCK="+dir+"/lock",
			"OTA_RESPAWN=0", "OTA_AGENT_STABLE=3600"), env...)
		return cmd
	}
}

// startOnce runs one start to its end and returns what it said. The loop it
// leaves behind has the output open, so that is a file and no pipe.
// TRLC-LINKS: REQ-SDS-176
func startOnce(t *testing.T, cmd *exec.Cmd) (string, error) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	cmd.Stdout, cmd.Stderr = f, f
	err = cmd.Run()
	out, _ := os.ReadFile(f.Name())
	return string(out), err
}

// bootLogOf waits for the marker in the stick's boot log.
// TRLC-LINKS: REQ-SDS-176
func bootLogOf(t *testing.T, dir, marker string) string {
	t.Helper()
	var b []byte
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		b, _ = os.ReadFile(filepath.Join(dir, "ota", "logs", "boot.log"))
		if strings.Contains(string(b), marker) {
			return string(b)
		}
	}
	t.Fatalf("no %q in the boot log:\n%s", marker, b)
	return ""
}

// A second start while the first one's loop runs, or while it is still at the
// commands file, starts nothing and says so; of several at once one runs.
// TRLC-LINKS: REQ-SDS-176
func TestASecondStartStartsNothing(t *testing.T) {
	dir, start := twoStarts(t, `echo x >> "$OTA_USB/ran"; while [ ! -f "$OTA_USB/go" ]; do sleep 0.1; done`, "OTA_AGENT_RUNS=1")
	writeStub(t, filepath.Join(dir, "commands"), "sleep 1")
	const starts = 4
	refused := make(chan bool, starts)
	for range starts {
		go func() {
			out, err := startOnce(t, start())
			refused <- err != nil && strings.Contains(out, "an agent loop already runs")
		}()
	}
	n := 0
	for range starts {
		if <-refused {
			n++
		}
	}
	bootLogOf(t, dir, "agent-start")
	out, err := startOnce(t, start()) // the loop holds the lock, its script has ended
	if n != starts-1 || err == nil || !strings.Contains(out, "an agent loop already runs") {
		t.Errorf("%d of %d refused at once; later: %v %s", n, starts, err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	log := bootLogOf(t, dir, "agent-loop-stop")
	if ran, _ := os.ReadFile(filepath.Join(dir, "ran")); string(ran) != "x\n" || strings.Count(log, "commands-run") != 1 {
		t.Errorf("agents started %q\n%s", ran, log)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "lock*")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// A lock whose holder has ended, or whose number another process has by now, or
// that no holder has written, does not keep the agent from starting; nor does a
// place where no lock can be made.
// TRLC-LINKS: REQ-SDS-176
func TestAStaleLockIsTaken(t *testing.T) {
	self := strconv.Itoa(os.Getpid())
	for _, holder := range []string{"", "999999999 1 x", self + " 1 x", self + " ", "none"} {
		dir, start := twoStarts(t, "exit 0", "OTA_AGENT_RUNS=1")
		lock := filepath.Join(dir, "lock")
		cmd := start()
		if holder == "none" {
			cmd.Env = append(cmd.Env, "OTA_LOCK=/dev/null/lock")
		} else {
			if err := os.Mkdir(lock, 0o750); err != nil {
				t.Fatal(err)
			}
			if holder != "" {
				if err := os.WriteFile(filepath.Join(lock, "holder"), []byte(holder+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if out, err := startOnce(t, cmd); err != nil {
			t.Errorf("holder %q: %v %s", holder, err, out)
			continue
		}
		bootLogOf(t, dir, "agent-loop-stop")
	}
}

// The loop that was killed leaves its lock; the next start takes it.
// TRLC-LINKS: REQ-SDS-176
func TestTheLoopKilledStartsAgain(t *testing.T) {
	dir, start := twoStarts(t, "sleep 1", "OTA_AGENT_RUNS=1000")
	if out, err := startOnce(t, start()); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	bootLogOf(t, dir, "agent-start")
	b, _ := os.ReadFile(filepath.Join(dir, "lock", "holder"))
	pid, _ := strconv.Atoi(strings.Fields(string(b) + " 0")[0])
	if pid < 2 {
		t.Fatalf("holder %q", b)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	cmd := start()
	cmd.Env = append(cmd.Env, "OTA_AGENT_RUNS=1")
	if out, err := startOnce(t, cmd); err != nil {
		t.Errorf("%v %s", err, out)
	}
	bootLogOf(t, dir, "agent-loop-stop")
}

// An agent that ends because another program has its port (status 75) is no
// failure of its slot: neither pointer changes. Another quick end still is.
// TRLC-LINKS: REQ-SDS-176
func TestATakenPortDoesNotSwitchTheSlot(t *testing.T) {
	for status, want := range map[string]string{"75": "A", "1": "B"} {
		dir, start := twoStarts(t, "exit "+status, "OTA_AGENT_RUNS=4")
		active := filepath.Join(dir, "ota", "agent.active")
		if err := os.WriteFile(active, []byte("A\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := startOnce(t, start()); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		log := bootLogOf(t, dir, "agent-loop-stop")
		if b, _ := os.ReadFile(active); string(b) != want+"\n" || strings.Contains(log, "agent-port-taken") != (want == "A") {
			t.Errorf("status %s: active %q\n%s", status, b, log)
		}
	}
}

// The time limit of the commands file ends with the commands: a sleep left
// behind would hold /dev/Gpmc as the factory app does.
// TRLC-LINKS: REQ-SDS-176
func TestTheCommandsLimitLeavesNoSleep(t *testing.T) {
	dir := t.TempDir()
	otaDir := filepath.Join(dir, "ota")
	writeStub(t, filepath.Join(otaDir, "agent.A"), "exit 0")
	writeStub(t, filepath.Join(dir, "commands"), "echo the commands ran")
	boot, _ := run(t, map[string]string{"OTA_USB": dir, "OTA_DIR": otaDir, "OTA_AGENT_RUNS": "1"}, "agent-loop-stop", 60*time.Second)
	procs, err := filepath.Glob("/proc/[0-9]*")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range procs {
		env, _ := os.ReadFile(filepath.Join(p, "environ")) // ended, or another user's: not the script's
		if !strings.Contains(string(env), "OTA_USB="+dir+"\x00") {
			continue
		}
		cmd, _ := os.ReadFile(filepath.Join(p, "cmdline"))
		if args := strings.Split(string(cmd), "\x00"); filepath.Base(args[0]) == "sleep" {
			t.Errorf("left behind: %q", args)
			if pid, err := strconv.Atoi(filepath.Base(p)); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}
	if !strings.Contains(boot, "the commands ran") || strings.Contains(boot, "commands-stopped") {
		t.Errorf("boot.log:\n%s", boot)
	}
}

// A plain file where the lock's directory belongs does not hold the start up:
// it goes on without a lock.
// TRLC-LINKS: REQ-SDS-176
func TestAFileAtTheLocksPlaceDoesNotStopTheStart(t *testing.T) {
	dir, start := twoStarts(t, "exit 0", "OTA_AGENT_RUNS=1")
	if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := start()
	late := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
	defer late.Stop()
	if out, err := startOnce(t, cmd); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	bootLogOf(t, dir, "agent-loop-stop")
}
