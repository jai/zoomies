//go:build darwin

package backend

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// reapBackend is a stub backend with one native slot and short reaper bounds.
func reapBackend(t *testing.T, listener string) (*ProcessBackend, string, string) {
	t.Helper()
	b, root := newStubProcessBackend(t)
	installStubRunner(t, root, stubVersion, listener, stubConfigOK)
	b.admissionFile = filepath.Join(root, "policy")
	slots := filepath.Join(root, "slots")
	data, _ := json.Marshal(ProcessAdmission{Directory: slots, Capacity: 1})
	if err := os.WriteFile(b.admissionFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	b.leftoverGrace = 200 * time.Millisecond
	b.leftoverTermWait = 300 * time.Millisecond
	b.reapRetry = 20 * time.Millisecond
	if os.Getenv("ZOOMIES_REAP_DEFAULTS") == "1" {
		b.leftoverGrace, b.leftoverTermWait = defaultLeftoverGrace, defaultLeftoverTermWait
	}
	return b, root, slots
}

// removeUntilDone calls Remove as the agent does, until it succeeds, and says
// how long that took.
func removeUntilDone(t *testing.T, b *ProcessBackend, h Handle, within time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	var err error
	for time.Since(start) < within {
		if err = b.Remove(context.Background(), h); err == nil {
			return time.Since(start)
		}
		if !errors.Is(err, ErrRemovalInProgress) {
			t.Fatalf("removal failed outright: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("not removed within %s: %v", within, err)
	return 0
}

func readPIDs(t *testing.T, path string, n int) []int {
	t.Helper()
	var pids []int
	waitFor(context.Background(), func() bool {
		data, _ := os.ReadFile(path)
		pids = pids[:0]
		for _, f := range strings.Fields(string(data)) {
			if p, err := strconv.Atoi(f); err == nil {
				pids = append(pids, p)
			}
		}
		return len(pids) >= n
	}, 5*time.Second, 20*time.Millisecond)
	if len(pids) < n {
		t.Fatalf("expected %d pids in %s, got %v", n, path, pids)
	}
	return pids
}

func slotTaken(slots string) bool {
	_, err := os.Stat(filepath.Join(slots, "1"))
	return err == nil
}

// startUnrelated starts work that is not the runner's but looks near it: the
// same user, started after the runner, one tailing its log from inside its
// directory, one plain.
func startUnrelated(t *testing.T, dir string) []*exec.Cmd {
	t.Helper()
	tail := exec.Command("/usr/bin/tail", "-f", filepath.Join(dir, runnerLogFile))
	tail.Dir = dir
	tail.Env = []string{"PATH=/usr/bin:/bin", "PWD=" + dir}
	plain := exec.Command("/bin/sleep", "300")
	plain.Env = []string{"PATH=/usr/bin:/bin"}
	var cmds []*exec.Cmd
	for _, c := range []*exec.Cmd{tail, plain} {
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	t.Cleanup(func() {
		for _, c := range cmds {
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	})
	return cmds
}

const stuckDescendants = `#!/bin/sh
export RUNNER_TEMP="$PWD/_work/_temp"
mkdir -p "$RUNNER_TEMP"
cat > "$RUNNER_TEMP/stuck.sh" <<'EOF'
trap '' TERM
echo $$ >> "$RUNNER_TEMP/../../pids"
while :; do sleep 0.2; done
EOF
sh "$RUNNER_TEMP/stuck.sh" &
sh -c 'sh "$RUNNER_TEMP/stuck.sh" & sh "$RUNNER_TEMP/stuck.sh"' &
echo ready
while :; do sleep 0.1; done
`

// A killed leader leaves TERM-resistant descendants in its group, which held
// the slot until a person signalled them (jai/ci#17, Agent Pager 12 Dec). The
// reaper ends them, unrelated work is untouched, and the next job starts.
func TestReapKilledLeaderStuckDescendantsAndTheNextJobStarts(t *testing.T) {
	b, _, slots := reapBackend(t, stuckDescendants)
	h, err := b.Create(context.Background(), processSpec())
	if err != nil {
		t.Fatal(err)
	}
	dir := string(h)
	waitForLog(t, dir, "ready", 5*time.Second)
	stuck := readPIDs(t, filepath.Join(dir, "pids"), 3)
	unrelated := startUnrelated(t, dir)

	leader := readPID(dir)
	if err := syscall.Kill(leader, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(context.Background(), func() bool { return !processAlive(leader) }, 5*time.Second, 10*time.Millisecond)
	if !runnerGroupAlive(leader) {
		t.Fatal("test setup: the group died with its leader")
	}
	// One is frozen, as the Agent Pager step's forked shell was: it never runs
	// again, so TERM alone does nothing. Stopped only now: a group orphaned
	// while a member is stopped gets SIGHUP from the kernel and would die.
	if err := syscall.Kill(stuck[0], syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	next := processSpec()
	next.Name, next.RunnerID = "zoomies-host-next", "run_10"
	if _, err := b.Create(context.Background(), next); err == nil || !strings.Contains(err.Error(), "native capacity is occupied") {
		t.Fatalf("a second job started while the leftovers held the slot: %v", err)
	}

	took := removeUntilDone(t, b, h, 60*time.Second)
	t.Logf("slot recovered %s after the leader was killed (grace %s, TERM wait %s)", took, b.leftoverGrace, b.leftoverTermWait)
	for _, pid := range stuck {
		if processAlive(pid) {
			t.Fatalf("stuck descendant %d survived", pid)
		}
	}
	if runnerGroupAlive(leader) || slotTaken(slots) {
		t.Fatal("group or slot survived the removal")
	}
	for _, c := range unrelated {
		if !processAlive(c.Process.Pid) {
			t.Fatalf("unrelated %s was signalled", c.Path)
		}
	}
	h2, err := b.Create(context.Background(), next)
	if err != nil {
		t.Fatalf("the next job did not start: %v", err)
	}
	waitForLog(t, string(h2), "ready", 5*time.Second)
	if err := b.Stop(context.Background(), h2, time.Second); err != nil {
		t.Fatal(err)
	}
	removeUntilDone(t, b, h2, 30*time.Second)
}

// setsidEscapee is a listener that starts a daemon which leaves the runner's
// group with setsid and ignores TERM. The daemon is a copy of this test binary
// in the runner's directory, as a tool the job built or downloaded would be:
// Apple's own binaries, such as /bin/bash, do not run from another path.
func setsidEscapee(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return `#!/bin/sh
export RUNNER_TEMP="$PWD/_work/_temp"
mkdir -p "$RUNNER_TEMP"
cp '` + self + `' "$RUNNER_TEMP/daemon"
ZOOMIES_REAP_HELPER=daemon ZOOMIES_REAP_PIDFILE="$PWD/escapee" /usr/bin/perl -e 'use POSIX qw(setsid); setsid() or die "setsid"; exec @ARGV' "$RUNNER_TEMP/daemon" -test.run='^TestReapHelperDaemon$' > /dev/null 2>&1 &
while [ ! -s "$PWD/escapee" ]; do sleep 0.05; done
echo ready
exit 0
`
}

// TestReapHelperDaemon is the escapee's body when the test binary runs as it;
// otherwise it does nothing.
func TestReapHelperDaemon(t *testing.T) {
	if os.Getenv("ZOOMIES_REAP_HELPER") != "daemon" {
		t.Skip("only runs as the escapee in TestReapEscapeeThatLeftTheGroup")
	}
	signal.Ignore(syscall.SIGTERM)
	if err := os.WriteFile(os.Getenv("ZOOMIES_REAP_PIDFILE"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		os.Exit(3)
	}
	for {
		time.Sleep(time.Hour)
	}
}

// A daemon that left the runner's group with setsid (Gradle's daemon, Trips
// 12 Dec) kept writing into the runner's directory. It is found because its
// executable is in the runner's directory, and ended; the group check alone
// never saw it.
func TestReapEscapeeThatLeftTheGroup(t *testing.T) {
	b, _, slots := reapBackend(t, setsidEscapee(t))
	h, err := b.Create(context.Background(), processSpec())
	if err != nil {
		t.Fatal(err)
	}
	dir := string(h)
	escapee := readPIDs(t, filepath.Join(dir, "escapee"), 1)[0]
	leader := readPID(dir)
	waitFor(context.Background(), func() bool { return !runnerGroupAlive(leader) }, 5*time.Second, 10*time.Millisecond)
	if p, err := procByPID(escapee); err != nil || p.PGID == leader {
		t.Fatalf("test setup: escapee %d is still in the group (%v)", escapee, err)
	}
	unrelated := startUnrelated(t, dir)

	took := removeUntilDone(t, b, h, 60*time.Second)
	t.Logf("escapee ended and slot recovered in %s", took)
	if processAlive(escapee) {
		t.Fatal("escapee survived")
	}
	if slotTaken(slots) {
		t.Fatal("slot not released")
	}
	for _, c := range unrelated {
		if !processAlive(c.Process.Pid) {
			t.Fatalf("unrelated %s was signalled", c.Path)
		}
	}
}

const leaderOnly = `#!/bin/sh
echo ready
while [ ! -f exit-leader ]; do sleep 0.05; done
exit 0
`

// A process that joined the group after the leader exited and names nothing of
// the runner cannot be proven the job's. It is never signalled; the slot stays
// taken, the stuck record is written for the host's alert, and both go once it
// exits.
func TestReapLeavesAnAmbiguousMemberAloneAndRecordsTheStuckSlot(t *testing.T) {
	b, _, slots := reapBackend(t, leaderOnly)
	b.leftoverGrace, b.stuckAfter = 0, 0
	h, err := b.Create(context.Background(), processSpec())
	if err != nil {
		t.Fatal(err)
	}
	dir := string(h)
	waitForLog(t, dir, "ready", 5*time.Second)
	leader := readPID(dir)
	// Keep the group alive across the leader's exit with a member of the
	// job's own, then add the stranger and let the job's member go.
	keeper := exec.Command("/usr/bin/perl", "-e", "setpgrp(0, $ARGV[0]) or die $!; sleep 60", strconv.Itoa(leader))
	if err := keeper.Start(); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "exit-leader"), nil, 0o600)
	waitFor(context.Background(), func() bool { return !processAlive(leader) }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(3 * startSlack / 2)
	release := filepath.Join(t.TempDir(), "release")
	stranger := exec.Command("/usr/bin/perl", "-e",
		"setpgrp(0, $ARGV[0]) or die $!; $SIG{TERM}='IGNORE'; sleep 0.1 until -e $ARGV[1]", strconv.Itoa(leader), release)
	if err := stranger.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(context.Background(), func() bool {
		p, err := procByPID(stranger.Process.Pid)
		return err == nil && p.PGID == leader
	}, 5*time.Second, 10*time.Millisecond)
	keeper.Process.Kill()
	keeper.Wait()

	err = b.Remove(context.Background(), h)
	if !errors.Is(err, ErrRemovalInProgress) {
		t.Fatalf("removal with an ambiguous member: %v", err)
	}
	if !processAlive(stranger.Process.Pid) {
		t.Fatal("ambiguous member was signalled")
	}
	if !slotTaken(slots) {
		t.Fatal("slot released while the group lives")
	}
	data, err := os.ReadFile(filepath.Join(slots, "1", stuckRecordFile))
	if err != nil {
		t.Fatalf("no stuck record: %v", err)
	}
	var rec stuckRecord
	if err := json.Unmarshal(data, &rec); err != nil || len(rec.Leftovers) == 0 || rec.Leftovers[0].PID != stranger.Process.Pid {
		t.Fatalf("stuck record %s (%v)", data, err)
	}

	os.WriteFile(release, nil, 0o600)
	stranger.Wait()
	removeUntilDone(t, b, h, 30*time.Second)
	if slotTaken(slots) {
		t.Fatal("slot not released after the member exited")
	}
}

// A PID is signalled only while it still names the process that was
// classified: a different start time means the PID was reused.
func TestReapNeverSignalsAReusedPID(t *testing.T) {
	c := exec.Command("/bin/sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Process.Kill(); _ = c.Wait() }()
	p, err := procByPID(c.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	stale := leftover{PID: p.PID, Start: p.Start.Add(time.Microsecond)}
	if signalVerified(stale, syscall.SIGKILL) {
		t.Fatal("signalled a PID whose start time differs")
	}
	time.Sleep(100 * time.Millisecond)
	if !processAlive(c.Process.Pid) {
		t.Fatal("the process at the reused PID was killed")
	}
	if !signalVerified(leftover{PID: p.PID, Start: p.Start}, syscall.SIGTERM) {
		t.Fatal("did not signal the classified process")
	}
}

// readEvidence reads a live process's executable and arguments.
func TestReadEvidenceOfALiveProcess(t *testing.T) {
	c := exec.Command("/bin/sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Process.Kill(); _ = c.Wait() }()
	time.Sleep(50 * time.Millisecond)
	ev, err := readEvidence(c.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Exe != "/bin/sleep" || len(ev.Argv) != 2 || ev.Argv[1] != "30" {
		t.Fatalf("evidence %+v", ev)
	}
}
