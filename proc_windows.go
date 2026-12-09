//go:build windows

package main

import (
	"os/exec"
	"strconv"
	"syscall"
	"unsafe"
)

const jobObjectExtendedLimitInformation = 9
const jobObjectLimitKillOnJobClose = 0x2000

type jobBasicLimit struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type jobIOCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobExtendedLimit struct {
	Basic                 jobBasicLimit
	IoInfo                jobIOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var (
	studioJob       syscall.Handle
	studioWorkers   []int
	studioPlayerPID int
	kernel32Job     = syscall.NewLazyDLL("kernel32.dll")
)

func ensureStudioJob() syscall.Handle {
	if studioJob != 0 {
		return studioJob
	}
	r, _, _ := kernel32Job.NewProc("CreateJobObjectW").Call(0, 0)
	if r == 0 {
		return 0
	}
	studioJob = syscall.Handle(r)
	info := jobExtendedLimit{}
	info.Basic.LimitFlags = jobObjectLimitKillOnJobClose
	kernel32Job.NewProc("SetInformationJobObject").Call(
		uintptr(studioJob),
		jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	return studioJob
}

func assignStudioJob(pid int) {
	if pid <= 0 {
		return
	}
	job := ensureStudioJob()
	if job == 0 {
		return
	}
	h, err := syscall.OpenProcess(0x0100|0x0001, false, uint32(pid))
	if err != nil {
		return
	}
	defer syscall.CloseHandle(h)
	kernel32Job.NewProc("AssignProcessToJobObject").Call(uintptr(job), uintptr(h))
}

func noteStudioWorker(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	assignStudioJob(pid)
	studioMu.Lock()
	studioWorkers = append(studioWorkers, pid)
	studioMu.Unlock()
}

func noteStudioPlayer(pid int) {
	assignStudioJob(pid)
	studioMu.Lock()
	studioPlayerPID = pid
	studioMu.Unlock()
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(0x1000, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var code uint32
	err = syscall.GetExitCodeProcess(h, &code)
	return err == nil && code == 259
}

func killPIDTree(pid int) {
	if pid <= 0 {
		return
	}
	cmd := exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	hideWindow(cmd)
	_ = cmd.Run()
}

func killStudioWorkers() {
	studioMu.Lock()
	cancel := studioCancel
	pids := append([]int(nil), studioWorkers...)
	studioWorkers = nil
	studioMu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, pid := range pids {
		killPIDTree(pid)
	}
}

func killStudioPlayer() {
	studioMu.Lock()
	pid := studioPlayerPID
	studioPlayerPID = 0
	studioMu.Unlock()
	killPIDTree(pid)
	hideStudioHost()
}
