package agent

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestStatePathIsInsideTheWorkDir(t *testing.T) {
	if got, want := StatePath("/var/lib/zoomies/work"), filepath.Join("/var/lib/zoomies/work", StateFile); got != want {
		t.Fatalf("StatePath = %q, want %q", got, want)
	}
}

func TestCredentialsRoundTrip(t *testing.T) {
	path := StatePath(filepath.Join(t.TempDir(), "work"))
	want := Credentials{HostID: "host-1", AgentToken: "secret-token", Controller: "https://controller:8080"}
	if err := Save(path, want); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got != want {
		t.Fatalf("Load = %+v, want %+v", got, want)
	}

	// The modes are POSIX facts; Windows reports 0666 and 0777 for anything
	// writable, and what keeps other accounts out there is the directory's
	// ACL, which the installer sets and this test cannot see.
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("credentials written as %04o, want 0600", perm)
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("Stat dir: %v", err)
	}
	if perm := dir.Mode().Perm(); perm != 0o700 {
		t.Fatalf("state directory created as %04o, want 0700", perm)
	}
}

func TestLoadRefusesAWorldReadableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the refusal reads POSIX mode bits, which Windows has none of; Load skips it there on purpose")
	}
	path := StatePath(t.TempDir())
	if err := Save(path, Credentials{HostID: "host-1", AgentToken: "secret-token"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("Chmod: %v", err)
	}

	_, err := Load(path)
	if err == nil {
		t.Fatal("Load accepted a credentials file every local user can read")
	}
	if !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("error does not say how to fix it: %v", err)
	}
}

func TestLoadReportsNotJoined(t *testing.T) {
	_, err := Load(StatePath(t.TempDir()))
	if !errors.Is(err, ErrNotJoined) {
		t.Fatalf("error = %v, want ErrNotJoined", err)
	}

	path := StatePath(t.TempDir())
	if err := os.WriteFile(path, []byte(`{"host_id":"h"}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := Load(path); !errors.Is(err, ErrNotJoined) {
		t.Fatalf("error = %v, want ErrNotJoined for credentials with no token", err)
	}
}

// A file with a host ID and agent token but no tunnel address cannot have
// come whole out of Save: it names a private connection this agent has no
// way to dial, and the error has to say so rather than reporting the host as
// merely unjoined.
func TestLoadNamesAMissingPrivateConnectionAddress(t *testing.T) {
	path := StatePath(t.TempDir())
	if err := os.WriteFile(path, []byte(`{"host_id":"h","agent_token":"t","controller_url":"tailcat://controller"}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, err := Load(path)
	if !errors.Is(err, ErrNotJoined) {
		t.Fatalf("error = %v, want it to still be ErrNotJoined", err)
	}
	for _, want := range []string{"private connection address", "Add a host"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q: %v", want, err)
		}
	}
}

func TestLoadRejectsGarbage(t *testing.T) {
	path := StatePath(t.TempDir())
	if err := os.WriteFile(path, []byte("host_id: h"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	_, err := Load(path)
	if err == nil || errors.Is(err, ErrNotJoined) {
		t.Fatalf("error = %v, want a parse failure", err)
	}
	if !strings.Contains(err.Error(), "re-join") {
		t.Fatalf("error does not tell the operator what to do: %v", err)
	}
}

func TestSaveRefusesIncompleteCredentials(t *testing.T) {
	if err := Save(StatePath(t.TempDir()), Credentials{HostID: "host-1"}); err == nil {
		t.Fatal("Save accepted credentials with no agent token")
	}
}

// Nothing in this codebase constructs credentials for a private connection
// without its address, but Valid is the one gate both Save and Load trust,
// so it has to refuse the shape on its own rather than by the accident of
// nothing yet calling it that way.
func TestSaveRefusesATailcatHostWithNoTunnelAddress(t *testing.T) {
	err := Save(StatePath(t.TempDir()), Credentials{HostID: "host-1", AgentToken: "secret-token", Controller: TailcatController})
	if err == nil {
		t.Fatal("Save accepted a tailcat host with no tunnel address")
	}
}

// An operator who keeps the token in a credentials folder links agent.json to
// it. Saving writes through the link, so the token never lands in the work
// directory and the link survives a re-join.
func TestSaveWritesThroughASymlinkedStateFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a symlink on Windows needs a privilege the test runner does not have")
	}
	work, creds := t.TempDir(), t.TempDir()
	real := filepath.Join(creds, "zoomies-agent.json")
	if err := os.WriteFile(real, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := StatePath(work)
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	want := Credentials{HostID: "host-1", AgentToken: "secret-token", Controller: "https://controller:8080"}
	if err := Save(link, want); err != nil {
		t.Fatalf("save: %v", err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("agent.json is no longer a symlink: %v, %v", info, err)
	}
	if info, err := os.Stat(real); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the linked file is not mode 0600: %v, %v", info, err)
	}
	got, err := Load(link)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.HostID != want.HostID || got.AgentToken != want.AgentToken {
		t.Fatalf("loaded %+v, want %+v", got, want)
	}
}

// A token linked into a folder others can write to could be swapped for a file
// of theirs, so Save refuses it.
func TestSaveRefusesALinkIntoAFolderOthersCanWrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no group or other write bits to check")
	}
	work, shared := t.TempDir(), t.TempDir()
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(shared, "zoomies-agent.json")
	if err := os.WriteFile(real, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := StatePath(work)
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	err := Save(link, Credentials{HostID: "host_1", AgentToken: "token"})
	if err == nil || !strings.Contains(err.Error(), "other users can write to") {
		t.Fatalf("Save = %v, want a refusal of the shared folder", err)
	}
	if raw, _ := os.ReadFile(real); len(raw) != 0 {
		t.Fatal("the token was written into the shared folder")
	}
}
