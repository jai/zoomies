//go:build darwin

package backend

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stubbornLauncher stands in for zoomies-tart-launcher killed outright, whose
// "tart run" survives the VM's deletion: it ignores TERM and names the runner's
// directory in its arguments, as `tart run --dir=runner:<dir>:ro` does. Its
// cleanup deletes the VM clone (a folder outside the runner's directory) and
// notes whether the "tart run" was still alive when it ran.
const stubbornLauncher = `#!/bin/sh
verb=$1
dir=$2
vm="$(dirname "$(dirname "$dir")")/vms/$(basename "$dir")"
case "$verb" in
run)
  mkdir -p "$vm"
  /bin/sh -c 'trap "" TERM; while :; do sleep 0.2; done' tart-run "--dir=runner:$dir:ro" &
  echo $! > "$dir/vm.pid"
  kill -9 $$
  ;;
cleanup)
  rm -rf "$vm"
  if kill -0 "$(cat "$dir/vm.pid" 2>/dev/null)" 2>/dev/null; then s=alive; else s=gone; fi
  echo "$s" >> "$(dirname "$(dirname "$dir")")/launcher-cleanups.txt"
  ;;
esac
`

// With a launcher (the Tart VM lane, jai/zoomies#1), the reaper ends what the
// launcher's own cleanup could not, and the launcher's cleanup still runs after
// it, before the slot is released: no VM clone outlives its slot.
func TestReapAKilledLauncherStillDeletesItsVMBeforeTheSlotIsFreed(t *testing.T) {
	b, root, slots := reapBackend(t, stubListener)
	launcher := filepath.Join(t.TempDir(), "launcher")
	if err := os.WriteFile(launcher, []byte(stubbornLauncher), 0o755); err != nil {
		t.Fatal(err)
	}
	b.launcher = launcher
	h, err := b.Create(context.Background(), processSpec())
	if err != nil {
		t.Fatal(err)
	}
	dir := string(h)
	run := readPIDs(t, filepath.Join(dir, "vm.pid"), 1)[0]
	t.Cleanup(func() {
		if p, err := os.FindProcess(run); err == nil {
			_ = p.Kill()
		}
	})
	vm := filepath.Join(root, "vms", filepath.Base(dir))
	if _, err := os.Stat(vm); err != nil {
		t.Fatalf("test setup: no VM clone: %v", err)
	}
	leader := readPID(dir)
	waitFor(context.Background(), func() bool { return !processAlive(leader) }, 5*time.Second, 10*time.Millisecond)
	if !runnerGroupAlive(leader) {
		t.Fatal("test setup: tart run left the group")
	}

	took := removeUntilDone(t, b, h, 90*time.Second)
	t.Logf("slot recovered %s after a killed launcher (launcher drain %s)", took, launcherGroupDrain)
	if processAlive(run) {
		t.Fatal("tart run survived")
	}
	if _, err := os.Stat(vm); !os.IsNotExist(err) {
		t.Fatalf("the VM clone outlived its slot: %v", err)
	}
	if slotTaken(slots) {
		t.Fatal("slot not released")
	}
	log, _ := os.ReadFile(filepath.Join(root, "launcher-cleanups.txt"))
	lines := strings.Fields(string(log))
	if len(lines) < 2 || lines[0] != "alive" || lines[len(lines)-1] != "gone" {
		t.Fatalf("cleanup did not run again after the reaper: %q", lines)
	}
}
