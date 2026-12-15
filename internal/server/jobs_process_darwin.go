//go:build darwin

package server

import (
	"fmt"
	"golang.org/x/sys/unix"
	"syscall"
	"time"
)

func jobProcessIdentity(pid int) (string, error) {
	info, err := jobProcessState(pid)
	return info.identity, err
}

func jobProcessState(pid int) (jobProcessInfo, error) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return jobProcessInfo{}, err
	}
	if proc.Proc.P_pid == 0 {
		return jobProcessInfo{}, syscall.ESRCH
	}
	return jobProcessInfo{identity: fmt.Sprintf("%d:%d", proc.Proc.P_starttime.Sec, proc.Proc.P_starttime.Usec), exited: proc.Proc.P_stat == darwinZombieState, pgid: int(proc.Eproc.Pgid)}, nil
}

// jobProcessStart is pid's start time at the kernel's microsecond precision.
func jobProcessStart(pid int) (time.Time, bool) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(proc.Proc.P_pid) != pid || proc.Proc.P_starttime.Sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(int64(proc.Proc.P_starttime.Sec), int64(proc.Proc.P_starttime.Usec)*1000), true
}

// SZOMB in the Darwin SDK sys/proc.h: an exited process awaiting its parent.
const darwinZombieState = 5

func processGroupHasLiveMembers(pgid int) bool {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return true
	}
	for _, p := range procs {
		if int(p.Eproc.Pgid) == pgid && p.Proc.P_stat != darwinZombieState {
			return true
		}
	}
	return false
}
func jobBootIdentity() (string, error) { return unix.Sysctl("kern.bootsessionuuid") }
