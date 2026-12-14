package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Leftover reaping on a native host.
//
// A runner's job can leave processes behind after the listener has exited:
// a step's shell the runner's own cancel grace did not reach (it kills only
// Runner.Worker), a build daemon that left the runner's process group with
// setsid (Gradle), or an app LaunchServices started outside the group. Each
// keeps the runner's slot, because the slot is freed only when nothing of the
// job is left running. Nobody was there to end them, so the slot stayed taken
// until a person did (jai/ci#17).
//
// The reaper ends them, but only what it can prove is the job's. macOS does not
// show another process's environment to a process that is not root, so the
// proof is the process table and each process's executable and arguments:
//
//   - In the runner's process group: the group id is the dead leader's pid,
//     the same user, the process started after the runner did, and either it
//     started before the leader exited (the group id could not have been
//     reused while the leader lived), or its executable or arguments name a
//     path inside the runner's directory, or its parent is a process already
//     proven the job's.
//   - Out of the group: the same user, no terminal, started after the runner
//     and before the leader exited, and either an orphan (its parent is
//     launchd, as a setsid daemon or an app LaunchServices started is once the
//     job is gone) whose executable or arguments name a path inside the
//     runner's directory (Gradle's daemon runs from GRADLE_USER_HOME there; a
//     test's app runs from derived data there), or a child of a process
//     already proven the job's. A command a person or an agent starts to look
//     at the directory after the job ended does not qualify.
//
// A process the reaper cannot prove is the job's is never signalled. If one of
// those keeps the group alive, the slot stays taken and an alert record is
// written for the host's operator after stuckAfter. Before each signal the
// process's start time is read again and must match to the microsecond, so a
// reused PID is not signalled.

const (
	// leftoverGrace lets a well-behaved process finish on its own after the
	// listener exits, before anything is signalled.
	defaultLeftoverGrace = 30 * time.Second
	// leftoverTermWait is how long TERM is given before KILL.
	defaultLeftoverTermWait = 5 * time.Second
	// stuckAfter is how long a slot may stay unrecovered before an alert record
	// is written.
	defaultStuckAfter = 10 * time.Minute
	// startSlack allows for the runner's start being recorded just after its
	// fork. A process of the job cannot start before its runner.
	startSlack = 2 * time.Second
	// defaultReapRetry is the first wait between attempts on one runner; it
	// doubles up to reapBackoffMax.
	defaultReapRetry = 15 * time.Second
	// reapBackoffMax caps the wait between attempts on one runner.
	reapBackoffMax = 2 * time.Minute
	// stuckRecordFile is written in the slot's lease directory, where the
	// host's own tooling already looks, while a slot cannot be recovered.
	stuckRecordFile = "stuck.json"
)

// procInfo is what the process table says about one process.
type procInfo struct {
	PID   int
	PPID  int
	PGID  int
	UID   uint32
	Start time.Time
	TTY   bool
	Comm  string
}

// procEvidence is what a process says about itself: its executable and its
// arguments.
type procEvidence struct {
	Exe  string
	Argv []string
}

type reapVerdict int

const (
	notOurs reapVerdict = iota
	ours
	ambiguous
)

// reapScope is one runner whose leftovers are being looked for.
type reapScope struct {
	Dir         string
	Leader      int
	RunnerStart time.Time
	// LeaderExit is when the leader exited, or the first time it was found
	// gone if that was not recorded: no later than the real exit.
	LeaderExit time.Time
	UID        uint32
	Self       int
	// RealDir is Dir with symlinks resolved (/var is /private/var on macOS),
	// since a process's paths may name either form. Empty when they match.
	RealDir string
}

// dirs are the forms of the runner's directory a process's paths may use.
func (s reapScope) dirs() []string {
	if s.RealDir == "" || s.RealDir == s.Dir {
		return []string{s.Dir}
	}
	return []string{s.Dir, s.RealDir}
}

// leftover is one process the reaper found, for logs and the alert record.
type leftover struct {
	PID    int       `json:"pid"`
	PGID   int       `json:"pgid"`
	Start  time.Time `json:"start"`
	Comm   string    `json:"comm"`
	Reason string    `json:"reason"`
}

// classify decides whether p belongs to the runner in s. parentOurs says its
// parent was already proven the job's. evidence is read only for processes
// that pass the cheap checks; it returns an error when the process cannot be
// read.
func classify(s reapScope, p procInfo, parentOurs bool, evidence func(pid int) (procEvidence, error)) (reapVerdict, string) {
	if p.PID <= 1 || p.PID == s.Self {
		return notOurs, ""
	}
	inGroup := p.PGID == s.Leader
	if p.UID != s.UID {
		if inGroup {
			return ambiguous, "in the runner's group but owned by another user"
		}
		return notOurs, ""
	}
	if s.RunnerStart.IsZero() {
		if inGroup {
			return ambiguous, "in the runner's group, but the runner's start time is unknown"
		}
		return notOurs, ""
	}
	if p.Start.Before(s.RunnerStart.Add(-startSlack)) {
		if inGroup {
			return ambiguous, "in the runner's group but started before the runner"
		}
		return notOurs, ""
	}
	beforeExit := !s.LeaderExit.IsZero() && !p.Start.After(s.LeaderExit.Add(startSlack))
	if !inGroup && (p.TTY || (!parentOurs && (p.PPID != 1 || !beforeExit))) {
		return notOurs, ""
	}
	if inGroup && beforeExit {
		// The group id cannot have been reused while the leader lived, so a
		// member that started before the leader exited joined the runner's
		// own group: a make, a simulator tool, a test app with relative
		// arguments.
		return ours, "in the runner's group since before the leader exited"
	}
	if parentOurs {
		if inGroup {
			return ours, "in the runner's group; a child of a leftover"
		}
		return ours, "left the runner's group; a child of a leftover"
	}
	ev, err := evidence(p.PID)
	if err != nil {
		if inGroup {
			return ambiguous, "in the runner's group but unreadable: " + err.Error()
		}
		return notOurs, ""
	}
	if inGroup {
		// Only the job's own processes can be in its group, so a path into the
		// runner's directory anywhere in the arguments is enough here.
		for _, dir := range s.dirs() {
			if why := pathEvidence(dir, ev); why != "" {
				return ours, "in the runner's group; " + why
			}
		}
		return ambiguous, "in the runner's group but names no path in the runner's directory"
	}
	// Outside the group anyone could have started it, such as a person running
	// a detached tail -f of the runner's log during the job, so an argument
	// naming the directory proves nothing. Only code that lives in the
	// runner's directory does.
	for _, dir := range s.dirs() {
		if why := escapeeEvidence(dir, ev); why != "" {
			return ours, "orphaned outside the runner's group; " + why
		}
	}
	return notOurs, ""
}

// escapeeEvidence names why a process outside the runner's group runs the
// runner's own code, or returns "": its executable is in the runner's
// directory (an app built by the job), or it is the JVM of Gradle's or
// Kotlin's daemon whose whole class path is in it (GRADLE_USER_HOME in the job
// folder).
func escapeeEvidence(dir string, ev procEvidence) string {
	if inside(dir, ev.Exe) {
		return "its executable is in the runner's directory"
	}
	if filepath.Base(ev.Exe) != "java" {
		return ""
	}
	cp, main := javaClassPath(ev.Argv)
	if len(cp) == 0 || !buildDaemonMains[main] {
		return ""
	}
	for _, entry := range cp {
		if !inside(dir, entry) {
			return ""
		}
	}
	return "a build daemon whose class path is in the runner's directory"
}

// buildDaemonMains are the main classes of the build daemons that leave a
// job's process group. Any other JVM could run code from elsewhere, such as the
// JDK's own modules, with a class path that happens to point into the runner.
var buildDaemonMains = map[string]bool{
	"org.gradle.launcher.daemon.bootstrap.GradleDaemon":          true,
	"org.jetbrains.kotlin.daemon.KotlinCompileDaemon":            true,
	"worker.org.gradle.process.internal.worker.GradleWorkerMain": true,
}

// javaValueFlags are java launcher options whose value is the next argument.
var javaValueFlags = map[string]bool{
	"-cp": true, "-classpath": true, "--class-path": true, "--add-modules": true, "--add-opens": true,
	"--add-exports": true, "--add-reads": true, "--enable-native-access": true,
}

// javaNotClassPathMode are java options that run something other than a main
// class from the class path: a jar's manifest, a module, a source file.
var javaNotClassPathMode = map[string]bool{
	"-jar": true, "-m": true, "--module": true, "-p": true, "--module-path": true,
	"--upgrade-module-path": true, "--source": true,
}

// javaClassPath reads a java command line in class-path mode: the class path,
// with any -javaagent jars, and the main class. It returns nothing for any
// other mode, for an option it cannot place, or when the class path is set
// more than once, since java then uses one and ignores the other.
func javaClassPath(argv []string) ([]string, string) {
	var found [][]string
	var agents []string
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		name, value, hasValue := strings.Cut(a, "=")
		if javaNotClassPathMode[name] || strings.HasPrefix(a, "--module=") {
			return nil, ""
		}
		if !strings.HasPrefix(a, "-") {
			if len(found) != 1 || strings.HasSuffix(a, ".java") {
				return nil, ""
			}
			return append(found[0], agents...), a
		}
		if agent, ok := strings.CutPrefix(a, "-javaagent:"); ok {
			// An agent runs code too, so it must come from the same place.
			jar, _, _ := strings.Cut(agent, "=")
			agents = append(agents, jar)
			continue
		}
		if name == "--class-path" && hasValue {
			found = append(found, filepath.SplitList(value))
			continue
		}
		if !javaValueFlags[a] {
			if strings.HasPrefix(a, "--") && !hasValue {
				// An unknown long option may take the next argument as its
				// value, so the main class cannot be placed.
				return nil, ""
			}
			continue
		}
		if i+1 >= len(argv) {
			return nil, ""
		}
		if a == "-cp" || a == "-classpath" || a == "--class-path" {
			found = append(found, filepath.SplitList(argv[i+1]))
		}
		i++
	}
	return nil, ""
}

// pathEvidence names why ev points into dir, or returns "".
func pathEvidence(dir string, ev procEvidence) string {
	if inside(dir, ev.Exe) {
		return "its executable is in the runner's directory"
	}
	for _, a := range ev.Argv {
		if a == dir || strings.Contains(a, dir+string(filepath.Separator)) {
			return "its arguments name the runner's directory"
		}
	}
	return ""
}

func inside(dir, path string) bool {
	if dir == "" || path == "" || !filepath.IsAbs(path) {
		return false
	}
	path = filepath.Clean(path)
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

// scanLeftovers sorts the process table into the runner's processes and the
// ones that look like its but cannot be proven. A child of a proven process is
// the job's too, so classification repeats until no verdict changes.
func scanLeftovers(s reapScope, procs []procInfo, evidence func(int) (procEvidence, error)) (mine, unsure []leftover) {
	verdict := make(map[int]reapVerdict, len(procs))
	reason := make(map[int]string, len(procs))
	for _, p := range procs {
		verdict[p.PID], reason[p.PID] = classify(s, p, false, evidence)
	}
	for changed := true; changed; {
		changed = false
		for _, p := range procs {
			if verdict[p.PID] == ours || verdict[p.PPID] != ours {
				continue
			}
			if v, why := classify(s, p, true, evidence); v == ours {
				verdict[p.PID], reason[p.PID], changed = ours, why, true
			}
		}
	}
	for _, p := range procs {
		l := leftover{PID: p.PID, PGID: p.PGID, Start: p.Start, Comm: p.Comm, Reason: reason[p.PID]}
		switch verdict[p.PID] {
		case ours:
			mine = append(mine, l)
		case ambiguous:
			unsure = append(unsure, l)
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].PID < mine[j].PID })
	sort.Slice(unsure, func(i, j int) bool { return unsure[i].PID < unsure[j].PID })
	return mine, unsure
}

// reapState is the reaper's memory of one runner directory.
type reapState struct {
	firstSeen time.Time
	next      time.Time
	attempts  int
	lastErr   error
	alerted   bool
}

func reapBackoff(attempts int, base time.Duration) time.Duration {
	d := base
	for i := 1; i < attempts && d < reapBackoffMax; i++ {
		d *= 2
	}
	if d > reapBackoffMax {
		d = reapBackoffMax
	}
	return d
}

// stuckRecord is what the host's operator tooling reads to raise an alert.
type stuckRecord struct {
	Runner    string     `json:"runner"`
	Leader    int        `json:"leader_pid"`
	Since     time.Time  `json:"since"`
	Updated   time.Time  `json:"updated"`
	Error     string     `json:"error"`
	Leftovers []leftover `json:"leftovers"`
}

func writeStuckRecord(leaseDir string, r stuckRecord) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(leaseDir, "."+stuckRecordFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(leaseDir, stuckRecordFile))
}

func describeLeftovers(ls []leftover) string {
	parts := make([]string, 0, len(ls))
	for _, l := range ls {
		parts = append(parts, fmt.Sprintf("%d %s (%s)", l.PID, l.Comm, l.Reason))
	}
	return strings.Join(parts, "; ")
}

// reapLeftovers ends the processes of the runner in dir that outlived its
// leader, and reports nil once none of them is left: no live process in the
// leader's group and no process of the job outside it. While some remain, it
// answers ErrRemovalInProgress, so the agent keeps the slot and asks again; it
// rescans no more often than its backoff allows. Processes it cannot prove are
// the job's are left alone, and after stuckAfter a stuck record is written in
// the slot's lease directory for the host's alerting.
func (b *ProcessBackend) reapLeftovers(ctx context.Context, dir string, leader int) error {
	if !reapSupported {
		return fmt.Errorf("backend: runner leader exited but its process group remains; retaining directory and slot")
	}
	now := time.Now()
	b.mu.Lock()
	st := b.reaps[dir]
	if st == nil {
		for d, other := range b.reaps {
			if now.Sub(other.firstSeen) > 24*time.Hour {
				delete(b.reaps, d)
			}
		}
		st = &reapState{firstSeen: now}
		b.reaps[dir] = st
	}
	if now.Before(st.next) && st.lastErr != nil {
		err := st.lastErr
		b.mu.Unlock()
		return err
	}
	b.mu.Unlock()

	meta, _ := readMeta(dir)
	since := st.firstSeen
	if exit, ok := readExit(dir); ok && exit.ExitedAt.Before(since) {
		since = exit.ExitedAt
	}
	// A live process at the leader's PID is not the leader: Stop has already
	// ended the leader or found its PID reused. Its group is not the job's.
	group := leader
	if processAlive(leader) {
		group = -1
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		realDir = ""
	}
	scope := reapScope{Dir: filepath.Clean(dir), RealDir: realDir, Leader: group, RunnerStart: meta.StartedAt, LeaderExit: since,
		UID: uint32(os.Getuid()), Self: os.Getpid()}
	procs, err := listProcs()
	if err != nil {
		return b.reapFailed(dir, leader, st, now, nil, fmt.Errorf("reading the process table: %w", err))
	}
	mine, unsure := scanLeftovers(scope, procs, readEvidence)
	// Nothing is signalled until the job's processes have had the grace to
	// finish on their own. A runner with nothing left is released at once.
	if wait := b.leftoverGrace - now.Sub(since); wait > 0 && (len(mine) > 0 || runnerGroupAlive(group)) {
		err := removingErr(fmt.Errorf("backend: the runner's leader exited %s ago; its leftovers get %s to finish",
			now.Sub(since).Round(time.Second), b.leftoverGrace))
		b.mu.Lock()
		st.next, st.lastErr = now.Add(wait), err
		b.mu.Unlock()
		return err
	}
	if len(mine) > 0 {
		b.log.Warn("ending a finished runner's leftover processes", "dir", dir, "leader", leader,
			"count", len(mine), "processes", describeLeftovers(mine))
		if err := endLeftovers(ctx, mine, b.leftoverTermWait); err != nil {
			b.log.Warn("a leftover process outlived KILL", "dir", dir, "error", err)
		}
		if procs, err = listProcs(); err != nil {
			return b.reapFailed(dir, leader, st, now, nil, fmt.Errorf("reading the process table: %w", err))
		}
		mine, unsure = scanLeftovers(scope, procs, readEvidence)
	}
	if len(mine) == 0 && !runnerGroupAlive(group) {
		b.mu.Lock()
		delete(b.reaps, dir)
		attempts := st.attempts
		b.mu.Unlock()
		if lease := b.processLease(dir); lease != nil {
			_ = os.Remove(filepath.Join(lease.Path, stuckRecordFile))
		}
		if attempts > 0 || len(unsure) > 0 || time.Since(st.firstSeen) > time.Second {
			b.log.Info("a finished runner's leftovers are gone", "dir", dir, "leader", leader,
				"recovered_in", time.Since(since).Round(time.Millisecond), "attempts", attempts+1)
		}
		return nil
	}
	left := append(append([]leftover{}, mine...), unsure...)
	if len(left) == 0 {
		return b.reapFailed(dir, leader, st, now, nil,
			fmt.Errorf("the runner's group %d still has members, but only zombies its parents have not reaped", group))
	}
	return b.reapFailed(dir, leader, st, now, left,
		fmt.Errorf("%d leftover process(es) remain; ambiguous ones are not signalled: %s", len(left), describeLeftovers(left)))
}

func (b *ProcessBackend) reapFailed(dir string, leader int, st *reapState, now time.Time, left []leftover, cause error) error {
	err := removingErr(fmt.Errorf("backend: runner leader exited but its leftovers remain; retaining slot: %v", cause))
	b.mu.Lock()
	st.attempts++
	st.next = now.Add(reapBackoff(st.attempts, b.reapRetry))
	st.lastErr = err
	alert := !st.alerted && now.Sub(st.firstSeen) >= b.stuckAfter
	if alert {
		st.alerted = true
	}
	firstSeen := st.firstSeen
	b.mu.Unlock()
	if alert {
		rec := stuckRecord{Runner: dir, Leader: leader, Since: firstSeen, Updated: now, Error: cause.Error(), Leftovers: left}
		if lease := b.processLease(dir); lease != nil {
			if werr := writeStuckRecord(lease.Path, rec); werr != nil {
				b.log.Error("could not write the stuck-slot record", "dir", dir, "error", werr)
			}
		}
		b.log.Error("a native slot was not recovered; its leftovers need a person", "dir", dir, "leader", leader,
			"stuck_for", now.Sub(firstSeen).Round(time.Second), "error", cause)
	}
	return err
}
