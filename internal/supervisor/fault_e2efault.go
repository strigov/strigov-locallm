//go:build e2efault

package supervisor

// FaultTreeNeverEmpty — только сборка e2efault (LOCALLM_E2E_FAULT=tree, сквозной J7 (г)): опрос группы всегда
// сообщает один активный процесс, выход дерева не подтверждается.
func (s *Supervisor) FaultTreeNeverEmpty() {
	s.jobActive = func(jobHandle) (uint32, error) { return 1, nil }
}
