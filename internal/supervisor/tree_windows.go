package supervisor

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// spawnFlags — флаги создания процесса рантайма (§7.2 v3): приостановленным и без окна. CREATE_BREAKAWAY_FROM_JOB не
// ставится: процесс и его потомки остаются и в job хоста, и в job запуска.
const spawnFlags = windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW

// jobBasicAccounting — JOBOBJECT_BASIC_ACCOUNTING_INFORMATION (в x/sys/windows структуры нет).
type jobBasicAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

// newLaunchJob — безымянный Job Object запуска без флагов ограничений (§7.2 v3). Дескриптор не наследуется.
func newLaunchJob() (windows.Handle, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("CreateJobObject: %w", err)
	}
	return h, nil
}

// assignToJob — AssignProcessToJobObject (шов теста — Supervisor.assign).
func assignToJob(job, proc windows.Handle) error {
	if err := windows.AssignProcessToJobObject(job, proc); err != nil {
		return fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	return nil
}

// jobActiveProcesses — ActiveProcesses job (JobObjectBasicAccountingInformation); шов теста — Supervisor.jobActive.
func jobActiveProcesses(job windows.Handle) (uint32, error) {
	info := new(jobBasicAccounting)
	var pin runtime.Pinner
	pin.Pin(info)
	err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(info)), uint32(unsafe.Sizeof(*info)), nil)
	pin.Unpin()
	if err != nil {
		return 0, fmt.Errorf("QueryInformationJobObject: %w", err)
	}
	return info.ActiveProcesses, nil
}

// jobProcessIDs — PID процессов job (JobObjectBasicProcessIdList), не больше 256.
func jobProcessIDs(job windows.Handle) ([]int, error) {
	type idList struct {
		Assigned, InList uint32
		IDs              [256]uintptr
	}
	list := new(idList)
	var pin runtime.Pinner
	pin.Pin(list)
	err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(list)), uint32(unsafe.Sizeof(*list)), nil)
	pin.Unpin()
	if err != nil {
		return nil, fmt.Errorf("QueryInformationJobObject: %w", err)
	}
	out := make([]int, 0, list.InList)
	for i := uint32(0); i < list.InList && i < uint32(len(list.IDs)); i++ {
		out = append(out, int(list.IDs[i]))
	}
	return out, nil
}

// terminateJob — TerminateJobObject job запуска (шов теста — Supervisor.terminate).
func terminateJob(p *proc) error {
	if err := windows.TerminateJobObject(p.job, 1); err != nil {
		return fmt.Errorf("TerminateJobObject: %w", err)
	}
	return nil
}

// resumeOnlyThread находит единственный поток приостановленного процесса pid снимком TH32CS_SNAPTHREAD и возобновляет
// его (§7.2 v3). Потоков не ровно один — ошибка, поток не возобновляется.
func resumeOnlyThread(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("CreateToolhelp32Snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)
	var threads []uint32
	te := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID == pid {
			threads = append(threads, te.ThreadID)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return fmt.Errorf("Thread32Next: %w", err)
	}
	if len(threads) != 1 {
		return fmt.Errorf("suspended process has %d threads, want 1", len(threads))
	}
	th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, threads[0])
	if err != nil {
		return fmt.Errorf("OpenThread: %w", err)
	}
	defer windows.CloseHandle(th)
	if _, err := windows.ResumeThread(th); err != nil {
		return fmt.Errorf("ResumeThread: %w", err)
	}
	return nil
}

var procIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// openJobMembers открывает (SYNCHRONIZE) процессы job, которых ещё нет в members. PID проверяется IsProcessInJob, поэтому
// чужой процесс с переиспользованным PID не попадает в список. Ядро уменьшает ActiveProcesses раньше, чем объект
// процесса становится сигнальным, поэтому выход дерева подтверждается и по этим дескрипторам.
func openJobMembers(job windows.Handle, members map[int]windows.Handle) {
	pids, err := jobProcessIDs(job)
	if err != nil {
		return
	}
	for _, pid := range pids {
		if _, ok := members[pid]; ok {
			continue
		}
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
		if err != nil {
			continue // процесс уже вышел
		}
		var in int32
		if r, _, _ := procIsProcessInJob.Call(uintptr(h), uintptr(job), uintptr(unsafe.Pointer(&in))); r == 0 || in == 0 {
			windows.CloseHandle(h)
			continue
		}
		members[pid] = h
	}
}

// membersExited — все процессы members завершились.
func membersExited(members map[int]windows.Handle) bool {
	for _, h := range members {
		if ev, err := windows.WaitForSingleObject(h, 0); err != nil || ev != windows.WAIT_OBJECT_0 {
			return false
		}
	}
	return true
}

func closeMembers(members map[int]windows.Handle) {
	for pid, h := range members {
		windows.CloseHandle(h)
		delete(members, pid)
	}
}

type jobHandle = windows.Handle

type processTree struct {
	job     jobHandle
	members map[int]windows.Handle // процессы job, открытые перед TerminateJobObject (под treeMu)
}

type treeHooks struct {
	// Тестовые швы (§7.2 v3): завершение job, помещение процесса в job, опрос job, задержка возобновления потока.
	terminate   func(*proc) error
	assign      func(job, proc windows.Handle) error
	jobActive   func(jobHandle) (uint32, error)
	resumeDelay time.Duration
}

func newTreeHooks() treeHooks {
	return treeHooks{terminate: terminateJob, assign: assignToJob, jobActive: jobActiveProcesses}
}

// startTree создаёт приостановленный процесс и помещает его в job до исполнения первой инструкции.
func (s *Supervisor) startTree(cmd *exec.Cmd) (processTree, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: spawnFlags}
	job, err := newLaunchJob()
	if err != nil {
		return processTree{}, err
	}
	if err := cmd.Start(); err != nil {
		windows.CloseHandle(job)
		return processTree{}, err
	}
	if err := s.enterJobAndResume(job, uint32(cmd.Process.Pid)); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		windows.CloseHandle(job)
		return processTree{}, err
	}
	return processTree{job: job}, nil
}

// enterJobAndResume помещает приостановленный процесс pid в job и возобновляет его поток.
func (s *Supervisor) enterJobAndResume(job windows.Handle, pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return fmt.Errorf("OpenProcess: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := s.assign(job, h); err != nil {
		return err
	}
	if s.resumeDelay > 0 {
		time.Sleep(s.resumeDelay)
	}
	return resumeOnlyThread(pid)
}

func (s *Supervisor) terminateTree(p *proc, attempt int) {
	if p.members == nil {
		p.members = map[int]windows.Handle{}
	}
	openJobMembers(p.job, p.members)
	if err := s.terminate(p); err != nil {
		s.log.Warn("TerminateJobObject failed", "model", p.model, "pid", p.pid, "gen", p.gen, "attempt", attempt, "err", err)
	}
}

func (s *Supervisor) treeActive(p *proc) (uint32, error) {
	n, err := s.jobActive(p.job)
	if err == nil && n == 0 && !membersExited(p.members) {
		return 1, nil
	}
	return n, err
}

func (p *proc) closeTree() {
	closeMembers(p.members)
	windows.CloseHandle(p.job)
}
