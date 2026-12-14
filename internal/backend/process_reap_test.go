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
	gradle := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "--add-opens=java.base/java.util=ALL-UNNAMED", "-Xmx512m", "-cp", dir + "/gradle/wrapper/dists/gradle-8.14/lib/gradle-daemon-main-8.14.jar", "-javaagent:" + dir + "/gradle/wrapper/dists/gradle-8.14/lib/agents/gradle-instrumentation-agent-8.14.jar", "-Dorg.gradle.appname=gradlew", "org.gradle.launcher.daemon.bootstrap.GradleDaemon", "8.14"}}
	app := procEvidence{Exe: dir + "/_work/_temp/pager-ui/derived/Build/Products/Debug/Agent Pager.app/Contents/MacOS/Agent Pager"}
	tail := procEvidence{Exe: "/usr/bin/tail", Argv: []string{"tail", "-f", dir + "/runner.log"}}
	sibling := procEvidence{Exe: "/bin/sleep", Argv: []string{"sh", dir + "-other/_work/_temp/x.sh"}}
	plain := procEvidence{Exe: "/bin/sleep", Argv: []string{"sleep", "60"}}
	script := procEvidence{Exe: "/bin/bash", Argv: []string{"bash", dir + "/_work/_temp/daemon.sh"}}
	kotlin := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-Xmx2g", "-cp", dir + "/_work/gradle/caches/k/kotlin-compiler.jar" + ":" + dir + "/_work/gradle/caches/k/kotlin-daemon.jar", "org.jetbrains.kotlin.daemon.KotlinCompileDaemon", "--daemon-runFilesPath", "/tmp/k"}}
	jar := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "--add-opens", "java.base/java.lang=ALL-UNNAMED", "-jar", dir + "/_work/tools/server.jar"}}
	foreignJava := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", "/Applications/IDE.app/lib/app.jar", "org.gradle.launcher.daemon.bootstrap.GradleDaemon", "-cp", dir + "/x.jar"}}
	mixedJava := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", dir + "/a.jar:/Users/jai/lib/b.jar", "org.gradle.launcher.daemon.bootstrap.GradleDaemon"}}
	cpThenJar := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", dir + "/app.jar", "-jar", "/Users/jai/unrelated.jar"}}
	twoCPs := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", dir + "/app.jar", "-classpath", "/Users/jai/lib/other.jar", "org.gradle.launcher.daemon.bootstrap.GradleDaemon"}}
	cpAndLongForm := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "--class-path=" + dir + "/app.jar", "-cp", "/Users/jai/lib/other.jar", "org.gradle.launcher.daemon.bootstrap.GradleDaemon"}}
	jarThenCPArg := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-jar", dir + "/_work/tools/server.jar", "-cp", "/Users/jai/x.jar"}}
	gd := "org.gradle.launcher.daemon.bootstrap.GradleDaemon"
	module := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", dir + "/lib.jar", "--module-path", "/outside", "-m", "other/Main"}}
	moduleEq := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", dir + "/lib.jar", "--module=other/Main"}}
	source := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", dir + "/lib.jar", "/Users/jai/Tool.java"}}
	sourceFlag := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "--source", "21", "-cp", dir + "/lib.jar", gd}}
	jdkMain := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", dir + "/lib.jar", "jdk.internal.jshell.tool.JShellToolProvider"}}
	unknownLong := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", dir + "/lib.jar", "--some-new-option", "other.Main", gd}}
	foreignAgent := procEvidence{Exe: "/jdk/bin/java", Argv: []string{"java", "-cp", dir + "/gradle-daemon-main.jar", "-javaagent:/Users/jai/agent.jar=opts", gd}}
	notJava := procEvidence{Exe: "/usr/bin/rsync", Argv: []string{"rsync", "-cp", dir + "/a.jar", "/backup"}}

	// /var is a symlink to /private/var on macOS, and a process's paths may
	// name the resolved form.
	t.Run("an app built in the runner's directory, named through its resolved path", func(t *testing.T) {
		linked := reapScope{Dir: "/var/folders/x/runners/r1", RealDir: "/private/var/folders/x/runners/r1", Leader: 99583,
			RunnerStart: start, LeaderExit: exited, UID: 501, Self: 4242}
		resolved := procEvidence{Exe: "/private/var/folders/x/runners/r1/_work/_temp/daemon"}
		p := procInfo{PID: 41, PPID: 1, PGID: 41, UID: 501, Start: after}
		if got, why := classify(linked, p, false, func(int) (procEvidence, error) { return resolved, nil }); got != ours {
			t.Fatalf("verdict %d (%s), want ours", got, why)
		}
		other := procEvidence{Exe: "/private/var/folders/x/runners/r10/daemon"}
		if got, _ := classify(linked, p, false, func(int) (procEvidence, error) { return other, nil }); got != notOurs {
			t.Fatalf("a sibling runner's resolved path was taken for this runner's: %d", got)
		}
	})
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
		{"a detached tail -f of the runner's log started during the job (review of 24f42ccc)", procInfo{PID: 23, PPID: 1, PGID: 23, UID: 501, Start: after}, false, tail, nil, notOurs},
		{"a detached shell script in the runner's directory: its interpreter is not the runner's", procInfo{PID: 24, PPID: 1, PGID: 24, UID: 501, Start: after}, false, script, nil, notOurs},
		{"Kotlin daemon orphaned outside the group", procInfo{PID: 25, PPID: 1, PGID: 25, UID: 501, Start: after}, false, kotlin, nil, ours},
		{"a JVM running a jar, even one in the runner's directory", procInfo{PID: 26, PPID: 1, PGID: 26, UID: 501, Start: after}, false, jar, nil, notOurs},
		{"a JVM whose main class gets the directory as a program argument", procInfo{PID: 27, PPID: 1, PGID: 27, UID: 501, Start: after}, false, foreignJava, nil, notOurs},
		{"a JVM with part of its class path outside the directory", procInfo{PID: 28, PPID: 1, PGID: 28, UID: 501, Start: after}, false, mixedJava, nil, notOurs},
		{"a JVM with a class path in the directory overridden by -jar elsewhere", procInfo{PID: 30, PPID: 1, PGID: 30, UID: 501, Start: after}, false, cpThenJar, nil, notOurs},
		{"a JVM given two class paths, one outside the directory", procInfo{PID: 31, PPID: 1, PGID: 31, UID: 501, Start: after}, false, twoCPs, nil, notOurs},
		{"a JVM given --class-path= and -cp", procInfo{PID: 32, PPID: 1, PGID: 32, UID: 501, Start: after}, false, cpAndLongForm, nil, notOurs},
		{"a JVM running a jar in the directory with a later -cp", procInfo{PID: 33, PPID: 1, PGID: 33, UID: 501, Start: after}, false, jarThenCPArg, nil, notOurs},
		{"a JVM running a module from outside with a class path in the directory", procInfo{PID: 34, PPID: 1, PGID: 34, UID: 501, Start: after}, false, module, nil, notOurs},
		{"a JVM running --module= with a class path in the directory", procInfo{PID: 35, PPID: 1, PGID: 35, UID: 501, Start: after}, false, moduleEq, nil, notOurs},
		{"a JVM launching a source file from outside", procInfo{PID: 36, PPID: 1, PGID: 36, UID: 501, Start: after}, false, source, nil, notOurs},
		{"a JVM in --source mode", procInfo{PID: 37, PPID: 1, PGID: 37, UID: 501, Start: after}, false, sourceFlag, nil, notOurs},
		{"a JVM running a JDK main class with a class path in the directory", procInfo{PID: 38, PPID: 1, PGID: 38, UID: 501, Start: after}, false, jdkMain, nil, notOurs},
		{"a Gradle daemon JVM with a -javaagent from outside the directory", procInfo{PID: 40, PPID: 1, PGID: 40, UID: 501, Start: after}, false, foreignAgent, nil, notOurs},
		{"a JVM with an unknown long option before the main class", procInfo{PID: 39, PPID: 1, PGID: 39, UID: 501, Start: after}, false, unknownLong, nil, notOurs},
		{"a non-JVM with a -cp argument into the directory", procInfo{PID: 29, PPID: 1, PGID: 29, UID: 501, Start: after}, false, notJava, nil, notOurs},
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
		{PID: 71, PPID: 1, PGID: 71, UID: 501, Start: at},     // setsid daemon run from the dir
		{PID: 72, PPID: 71, PGID: 71, UID: 501, Start: at},    // its worker
		{PID: 81, PPID: 900, PGID: 50, UID: 501, Start: late}, // joined the group after the leader exited, names nothing
		{PID: 91, PPID: 900, PGID: 91, UID: 501, Start: at},   // unrelated
	}
	ev := func(pid int) (procEvidence, error) {
		switch pid {
		case 61:
			return procEvidence{Exe: "/bin/sh", Argv: []string{"sh", dir + "/_work/_temp/s.sh"}}, nil
		case 71:
			return procEvidence{Exe: dir + "/_work/_temp/daemon", Argv: []string{"daemon"}}, nil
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
