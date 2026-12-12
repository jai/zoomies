package backend

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestClassifyProvesOwnershipBeforeAnySignal(t *testing.T) {
	start := time.Date(2026, 12, 12, 9, 56, 12, 0, time.UTC)
	dir := "/w/runners/zoomies-ap-mac-mrv7hyky"
	after := start.Add(90 * time.Minute)
	exited := after.Add(5 * time.Minute)
	later := exited.Add(time.Minute)
	s := reapScope{Dir: dir, Leader: 99583, RunnerStart: start, LeaderExit: exited, UID: 501, Self: 4242}
	step := procEvidence{Exe: "/opt/homebrew/bin/bash", Argv: []string{"bash", "-e", dir + "/_work/_temp/a1.sh"}}
	gradle := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", dir + "/gradle/wrapper/dists/gradle-8.14/lib/gradle-launcher.jar", "GradleDaemon"}}
	app := procEvidence{Exe: dir + "/_work/_temp/pager-ui/derived/Build/Products/Debug/Agent Pager.app/Contents/MacOS/Agent Pager"}
	tail := procEvidence{Exe: "/usr/bin/tail", Argv: []string{"tail", "-f", dir + "/runner.log"}}
	sibling := procEvidence{Exe: "/bin/sleep", Argv: []string{"sh", dir + "-other/_work/_temp/x.sh"}}
	plain := procEvidence{Exe: "/bin/sleep", Argv: []string{"sleep", "60"}}

	cases := []struct {
		name   string
		p      procInfo
		parent bool
		ev     procEvidence
		err    error
		want   reapVerdict
	}{
		{"step shell left in the dead leader's group", procInfo{PID: 26276, PPID: 1, PGID: 99583, UID: 501, Start: after}, false, step, nil, ours},
		{"its forked child that never exec'd", procInfo{PID: 26291, PPID: 26276, PGID: 99583, UID: 501, Start: after}, false, step, nil, ours},
		{"group member that is a leftover's child", procInfo{PID: 6, PPID: 26276, PGID: 99583, UID: 501, Start: after}, true, plain, nil, ours},
		{"group member from before the leader exited, naming nothing (make)", procInfo{PID: 5, PPID: 1, PGID: 99583, UID: 501, Start: after}, false, plain, nil, ours},
		{"group member that joined after the leader exited, naming nothing", procInfo{PID: 7, PPID: 900, PGID: 99583, UID: 501, Start: later}, false, plain, nil, ambiguous},
		{"group member that joined after the leader exited, naming the directory", procInfo{PID: 21, PPID: 1, PGID: 99583, UID: 501, Start: later}, false, step, nil, ours},
		{"group member older than the runner (reused group id)", procInfo{PID: 8, PGID: 99583, UID: 501, Start: start.Add(-time.Hour)}, true, step, nil, ambiguous},
		{"group member of another user", procInfo{PID: 9, PGID: 99583, UID: 0, Start: after}, true, step, nil, ambiguous},
		{"group member that cannot be read", procInfo{PID: 10, PPID: 1, PGID: 99583, UID: 501, Start: later}, false, procEvidence{}, errors.New("EPERM"), ambiguous},
		{"Gradle daemon orphaned outside the group", procInfo{PID: 11, PPID: 1, PGID: 11, UID: 501, Start: after}, false, gradle, nil, ours},
		{"the Gradle daemon's worker", procInfo{PID: 19, PPID: 11, PGID: 11, UID: 501, Start: after}, true, plain, nil, ours},
		{"app LaunchServices started from the runner's build", procInfo{PID: 12, PPID: 1, PGID: 12, UID: 501, Start: after}, false, app, nil, ours},
		{"a person or agent tailing the runner's log", procInfo{PID: 13, PPID: 900, PGID: 13, UID: 501, Start: after}, false, tail, nil, notOurs},
		{"a detached tail started after the job ended", procInfo{PID: 22, PPID: 1, PGID: 22, UID: 501, Start: later}, false, tail, nil, notOurs},
		{"Gradle daemon while its client still lives", procInfo{PID: 20, PPID: 900, PGID: 20, UID: 501, Start: after}, false, gradle, nil, notOurs},
		{"an orphan with a terminal", procInfo{PID: 14, PPID: 1, PGID: 14, UID: 501, Start: after, TTY: true}, false, gradle, nil, notOurs},
		{"an orphan older than the runner", procInfo{PID: 15, PPID: 1, PGID: 15, UID: 501, Start: start.Add(-time.Minute)}, false, gradle, nil, notOurs},
		{"another runner whose name shares the prefix", procInfo{PID: 16, PPID: 1, PGID: 16, UID: 501, Start: after}, false, sibling, nil, notOurs},
		{"unrelated orphan", procInfo{PID: 17, PPID: 1, PGID: 17, UID: 501, Start: after}, false, plain, nil, notOurs},
		{"another user's orphan", procInfo{PID: 18, PPID: 1, PGID: 18, UID: 0, Start: after}, false, gradle, nil, notOurs},
		{"the agent itself", procInfo{PID: 4242, PGID: 99583, UID: 501, Start: after}, false, step, nil, notOurs},
		{"launchd", procInfo{PID: 1, PGID: 1, UID: 0, Start: after}, false, step, nil, notOurs},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, why := classify(s, c.p, c.parent, func(int) (procEvidence, error) { return c.ev, c.err })
			if got != c.want {
				t.Fatalf("verdict %d (%s), want %d", got, why, c.want)
			}
		})
	}
}

// The reaper sees one snapshot: a child of a proven leftover is the job's even
// when it names nothing itself, in the group or out of it.
func TestScanLeftoversFollowsChildrenOfProvenLeftovers(t *testing.T) {
	start := time.Now().Add(-time.Hour)
	dir := "/w/r"
	at := start.Add(time.Minute)
	s := reapScope{Dir: dir, Leader: 50, RunnerStart: start, LeaderExit: at.Add(time.Minute), UID: 501, Self: 1}
	late := at.Add(10 * time.Minute)
	procs := []procInfo{
		{PID: 61, PPID: 1, PGID: 50, UID: 501, Start: at},     // step shell, names the dir
		{PID: 62, PPID: 61, PGID: 50, UID: 501, Start: at},    // its sleep
		{PID: 63, PPID: 62, PGID: 50, UID: 501, Start: at},    // grandchild
		{PID: 71, PPID: 1, PGID: 71, UID: 501, Start: at},     // setsid daemon, names the dir
		{PID: 72, PPID: 71, PGID: 71, UID: 501, Start: at},    // its worker
		{PID: 81, PPID: 900, PGID: 50, UID: 501, Start: late}, // joined the group after the leader exited, names nothing
		{PID: 91, PPID: 900, PGID: 91, UID: 501, Start: at},   // unrelated
	}
	ev := func(pid int) (procEvidence, error) {
		if pid == 61 || pid == 71 {
			return procEvidence{Exe: "/bin/sh", Argv: []string{"sh", dir + "/_work/_temp/s.sh"}}, nil
		}
		return procEvidence{Exe: "/bin/sleep", Argv: []string{"sleep", "9"}}, nil
	}
	mine, unsure := scanLeftovers(s, procs, ev)
	var got []int
	for _, l := range mine {
		got = append(got, l.PID)
	}
	if fmt.Sprint(got) != "[61 62 63 71 72]" {
		t.Fatalf("mine %v", got)
	}
	if len(unsure) != 1 || unsure[0].PID != 81 {
		t.Fatalf("unsure %+v", unsure)
	}
}

func TestClassifyWithoutARunnerStartSignalsNothing(t *testing.T) {
	s := reapScope{Dir: "/w/r", Leader: 5, LeaderExit: time.Now().Add(time.Hour), UID: 501}
	ev := procEvidence{Exe: "/w/r/bin/x"}
	if v, _ := classify(s, procInfo{PID: 6, PGID: 5, UID: 501, Start: time.Now()}, false, func(int) (procEvidence, error) { return ev, nil }); v != ambiguous {
		t.Fatalf("group member with unknown runner start: %d", v)
	}
	if v, _ := classify(s, procInfo{PID: 7, PPID: 1, PGID: 7, UID: 501, Start: time.Now()}, false, func(int) (procEvidence, error) { return ev, nil }); v != notOurs {
		t.Fatalf("orphan with unknown runner start: %d", v)
	}
}

func TestReapBackoffGrowsAndCaps(t *testing.T) {
	want := []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 2 * time.Minute}
	for i, w := range want {
		if got := reapBackoff(i+1, defaultReapRetry); got != w {
			t.Fatalf("attempt %d: %s, want %s", i+1, got, w)
		}
	}
}
