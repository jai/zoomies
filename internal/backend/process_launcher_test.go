package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stubLauncher stands in for a launcher such as contrib/tart/zoomies-tart-launcher.
// "run" records how it was called and then runs the listener itself, the way a
// real launcher runs it somewhere else; "cleanup" records that it was asked, and
// fails when the runner directory holds a file named cleanup-fails.
const stubLauncher = `#!/bin/sh
verb=$1
dir=$2
case "$verb" in
run)
  shift 2
  echo "$verb $dir $*" > "$dir/launcher-args.txt"
  exec "$@"
  ;;
cleanup)
  echo "$dir" >> "$(dirname "$(dirname "$dir")")/launcher-cleanups.txt"
  [ ! -e "$dir/cleanup-fails" ] || { echo "the VM would not delete"; exit 1; }
  ;;
esac
`

func newLaunchedProcessBackend(t *testing.T) (*ProcessBackend, string) {
	t.Helper()
	b, root := newStubProcessBackend(t)
	launcher := filepath.Join(t.TempDir(), "launcher")
	if err := os.WriteFile(launcher, []byte(stubLauncher), 0o755); err != nil {
		t.Fatal(err)
	}
	b.launcher = launcher
	return b, root
}

func TestALauncherRunsTheListenerWithItsEnvironment(t *testing.T) {
	requireUnix(t)
	b, _ := newLaunchedProcessBackend(t)
	spec := processSpec()

	h, err := b.Create(context.Background(), spec)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _ = b.Remove(context.Background(), h) })
	dir := string(h)
	waitForLog(t, dir, "listener started", 5*time.Second)

	args, err := os.ReadFile(filepath.Join(dir, "launcher-args.txt"))
	if err != nil {
		t.Fatalf("the launcher was not run: %v", err)
	}
	want := "run " + dir + " " + filepath.Join(dir, listenerPath) + " run"
	if got := strings.TrimSpace(string(args)); got != want {
		t.Fatalf("launcher arguments = %q, want %q", got, want)
	}
	if strings.Contains(string(args), spec.Credentials.JITConfig) {
		t.Fatal("the JIT config is on the launcher's command line, where ps can read it")
	}
	jit, err := os.ReadFile(filepath.Join(dir, "listener-jitconfig.txt"))
	if err != nil || string(jit) != spec.Credentials.JITConfig {
		t.Fatalf("the listener behind the launcher did not get the JIT config in its environment: %q, %v", jit, err)
	}
	waitForPhase(t, b, h, PhaseRunning, 5*time.Second)
}

func TestRemovingALaunchedRunnerAsksTheLauncherToCleanUp(t *testing.T) {
	requireUnix(t)
	b, root := newLaunchedProcessBackend(t)

	h, err := b.Create(context.Background(), processSpec())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	dir := string(h)
	waitForLog(t, dir, "listener started", 5*time.Second)
	if err := b.Remove(context.Background(), h); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the runner directory survived its removal: %v", err)
	}
	cleanups, err := os.ReadFile(filepath.Join(root, "launcher-cleanups.txt"))
	if err != nil || !strings.Contains(string(cleanups), dir) {
		t.Fatalf("the launcher was not asked to clean up %s: %q, %v", dir, cleanups, err)
	}
}

// A launcher that cannot clean up has left something behind, such as a VM. The
// directory, and with it the slot, stays until a later pass succeeds, so the
// host never runs more of them than its capacity.
func TestAFailedCleanupKeepsTheRunnerDirectory(t *testing.T) {
	requireUnix(t)
	b, _ := newLaunchedProcessBackend(t)

	h, err := b.Create(context.Background(), processSpec())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	dir := string(h)
	waitForLog(t, dir, "listener started", 5*time.Second)
	if err := os.WriteFile(filepath.Join(dir, "cleanup-fails"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err = b.Remove(context.Background(), h)
	if err == nil || !strings.Contains(err.Error(), "the VM would not delete") {
		t.Fatalf("remove = %v, want the launcher's failure", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the runner directory was deleted although cleanup failed: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "cleanup-fails")); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove(context.Background(), h); err != nil {
		t.Fatalf("a second remove after cleanup recovers: %v", err)
	}
}

// killedLauncher starts a stand-in for "tart run" in its own process group and
// then dies by SIGKILL, so it never tears anything down itself; its cleanup
// stops the stand-in the way the real one deletes the VM by name.
const killedLauncher = `#!/bin/sh
verb=$1
dir=$2
case "$verb" in
run)
  sleep 600 &
  echo $! > "$dir/vm.pid"
  kill -9 $$
  ;;
cleanup)
  [ ! -f "$dir/vm.pid" ] || kill "$(cat "$dir/vm.pid")" 2>/dev/null || true
  echo "$dir" >> "$(dirname "$(dirname "$dir")")/launcher-cleanups.txt"
  ;;
esac
`

// A launcher killed outright leaves its VM in the runner's process group. Removing
// the runner asks the launcher to clean up, the group drains, and the slot is freed
// rather than kept forever behind "its process group remains".
func TestAKilledLauncherDoesNotLeakItsVMOrSlot(t *testing.T) {
	requireUnix(t)
	b, root := newStubProcessBackend(t)
	launcher := filepath.Join(t.TempDir(), "launcher")
	if err := os.WriteFile(launcher, []byte(killedLauncher), 0o755); err != nil {
		t.Fatal(err)
	}
	b.launcher = launcher

	h, err := b.Create(context.Background(), processSpec())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	dir := string(h)
	pidFile := filepath.Join(dir, "vm.pid")
	var vm int
	if !waitFor(context.Background(), func() bool {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		_, err = fmt.Sscan(string(raw), &vm)
		return err == nil && vm > 0
	}, 5*time.Second, 10*time.Millisecond) {
		t.Fatal("the launcher never started its stand-in VM")
	}
	t.Cleanup(func() {
		if p, err := os.FindProcess(vm); err == nil {
			_ = p.Kill()
		}
	})
	leader := readPID(dir)
	if !waitFor(context.Background(), func() bool { return !processAlive(leader) }, 5*time.Second, 10*time.Millisecond) {
		t.Fatal("the launcher did not die")
	}
	if !runnerGroupAlive(leader) {
		t.Fatal("the stand-in VM left the runner's process group, so this test proves nothing")
	}

	if err := b.Remove(context.Background(), h); err != nil {
		t.Fatalf("remove after a killed launcher: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the runner directory, and with it the slot, survived: %v", err)
	}
	if processAlive(vm) {
		t.Fatal("the stand-in VM is still running")
	}
	cleanups, err := os.ReadFile(filepath.Join(root, "launcher-cleanups.txt"))
	if err != nil || !strings.Contains(string(cleanups), dir) {
		t.Fatalf("the launcher was not asked to clean up %s: %q, %v", dir, cleanups, err)
	}
}

// A start that fails after the launcher began, for example because the launcher
// was killed before its process could be recorded, still asks the launcher to
// clean up: it may already have cloned a VM.
func TestAFailedStartAsksTheLauncherToCleanUp(t *testing.T) {
	requireUnix(t)
	b, root := newLaunchedProcessBackend(t)
	identifyProcess = func(int) (string, error) { return "", errors.New("the process is gone") }
	t.Cleanup(func() { identifyProcess = processIdentity })

	if _, err := b.Create(context.Background(), processSpec()); err == nil {
		t.Fatal("create succeeded although the process could not be recorded")
	}
	cleanups, err := os.ReadFile(filepath.Join(root, "launcher-cleanups.txt"))
	if err != nil || len(strings.TrimSpace(string(cleanups))) == 0 {
		t.Fatalf("the launcher was not asked to clean up after a failed start: %q, %v", cleanups, err)
	}
	dir := strings.TrimSpace(string(cleanups))
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the runner directory survived a failed start that was cleaned up: %v", err)
	}
}
