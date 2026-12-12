//go:build darwin || linux

package supervisor

import (
	"errors"
	"os/exec"
	"syscall"
)

// EnterJob сохраняет интерфейс хоста. На Unix сам хост остаётся в группе терминала,
// чтобы получать Ctrl+C. Отдельную группу создаём только для запуска модели.
func EnterJob() error { return nil }

type processTree struct {
	pgid jobHandle // обнуляем при первом ESRCH, чтобы не обращаться к освободившемуся номеру
}

type jobHandle = int

type treeHooks struct {
	jobActive func(jobHandle) (uint32, error)
}

func newTreeHooks() treeHooks { return treeHooks{jobActive: jobActiveProcesses} }

func (s *Supervisor) startTree(cmd *exec.Cmd) (processTree, error) {
	// setpgid(0, 0) выполняется до exec, поэтому даже ранние потомки наследуют группу.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return processTree{}, err
	}
	return processTree{pgid: cmd.Process.Pid}, nil
}

// signalTree вызывается только под treeMu. Отрицательный идентификатор адресует
// всю группу, в том числе после самостоятельного выхода ведущего процесса.
func signalTree(pgid int, sig syscall.Signal) error {
	if pgid <= 1 {
		return syscall.EINVAL // исключить особые адреса kill(0, ...) и kill(-1, ...)
	}
	return syscall.Kill(-pgid, sig)
}

func (s *Supervisor) terminateTree(p *proc, attempt int) {
	if p.pgid == 0 {
		return
	}
	sig := syscall.SIGTERM
	if attempt > 1 {
		sig = syscall.SIGKILL
	}
	if err := signalTree(p.pgid, sig); errors.Is(err, syscall.ESRCH) {
		p.pgid = 0
	} else if err != nil {
		s.log.Warn("backend group signal failed", "model", p.model, "pid", p.pid, "signal", sig, "err", err)
	}
}

// kill(-pgid, 0) проверяет наличие группы без отправки сигнала. Только ESRCH
// подтверждает исчезновение. В частности, EPERM не означает выход группы.
func jobActiveProcesses(pgid jobHandle) (uint32, error) {
	if pgid == 0 {
		return 0, nil
	}
	err := signalTree(pgid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return 0, nil
	}
	return 1, err
}

func (s *Supervisor) treeActive(p *proc) (uint32, error) {
	n, err := s.jobActive(p.pgid)
	if err == nil && n == 0 {
		p.pgid = 0
	}
	return n, err
}

func (p *proc) closeTree() { p.pgid = 0 }
