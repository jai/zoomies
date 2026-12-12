//go:build darwin

package backend

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const reapSupported = true

// szomb is the kinfo_proc p_stat of a zombie (sys/proc.h SZOMB).
const szomb = 5

func kinfoToProc(k *unix.KinfoProc) procInfo {
	comm := k.Proc.P_comm[:]
	if i := bytes.IndexByte(comm, 0); i >= 0 {
		comm = comm[:i]
	}
	return procInfo{
		PID:   int(k.Proc.P_pid),
		PPID:  int(k.Eproc.Ppid),
		PGID:  int(k.Eproc.Pgid),
		UID:   k.Eproc.Ucred.Uid,
		Start: time.Unix(k.Proc.P_starttime.Sec, int64(k.Proc.P_starttime.Usec)*1000),
		TTY:   k.Eproc.Tdev != -1,
		Comm:  string(comm),
	}
}

func listProcs() ([]procInfo, error) {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	out := make([]procInfo, 0, len(ks))
	for i := range ks {
		// A zombie cannot be signalled and goes when its parent reaps it.
		if ks[i].Proc.P_pid > 0 && ks[i].Proc.P_stat != szomb {
			out = append(out, kinfoToProc(&ks[i]))
		}
	}
	return out, nil
}

func procByPID(pid int) (procInfo, error) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return procInfo{}, err
	}
	if k.Proc.P_pid != int32(pid) {
		return procInfo{}, os.ErrProcessDone
	}
	return kinfoToProc(k), nil
}

// readEvidence reads KERN_PROCARGS2: argc, the executable path, then argv,
// each NUL-terminated. The environment follows for root only, so it is not
// read.
func readEvidence(pid int) (procEvidence, error) {
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return procEvidence{}, err
	}
	if len(buf) < 4 {
		return procEvidence{}, errors.New("short procargs")
	}
	argc := int(binary.LittleEndian.Uint32(buf[:4]))
	rest := buf[4:]
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return procEvidence{}, errors.New("no executable path")
	}
	ev := procEvidence{Exe: string(rest[:i])}
	rest = bytes.TrimLeft(rest[i:], "\x00")
	for len(ev.Argv) < argc && len(rest) > 0 {
		j := bytes.IndexByte(rest, 0)
		if j < 0 {
			j = len(rest)
		}
		ev.Argv = append(ev.Argv, string(rest[:j]))
		if j == len(rest) {
			break
		}
		rest = rest[j+1:]
	}
	return ev, nil
}

// signalVerified sends sig to l.PID only if the PID still names the process
// that was classified: same start time, to the microsecond.
func signalVerified(l leftover, sig syscall.Signal) bool {
	p, err := procByPID(l.PID)
	if err != nil || !p.Start.Equal(l.Start) {
		return false
	}
	return syscall.Kill(l.PID, sig) == nil
}

func aliveVerified(l leftover) bool {
	p, err := procByPID(l.PID)
	return err == nil && p.Start.Equal(l.Start)
}

// endLeftovers sends TERM to each, waits up to wait for them to go, then
// KILLs what is left and waits killGrace.
func endLeftovers(ctx context.Context, ls []leftover, wait time.Duration) error {
	for _, l := range ls {
		signalVerified(l, syscall.SIGTERM)
	}
	anyAlive := func() bool {
		for _, l := range ls {
			if aliveVerified(l) {
				return true
			}
		}
		return false
	}
	if waitFor(ctx, func() bool { return !anyAlive() }, wait, 50*time.Millisecond) {
		return nil
	}
	for _, l := range ls {
		signalVerified(l, syscall.SIGKILL)
	}
	if !waitFor(ctx, func() bool { return !anyAlive() }, killGrace, 50*time.Millisecond) {
		return fmt.Errorf("leftover processes survived KILL")
	}
	return nil
}
