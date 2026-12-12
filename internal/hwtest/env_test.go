package hwtest

import (
	"strings"
	"testing"
)

func TestFindStrataPythonOrphanDoesNotLeakCommandLine(t *testing.T) {
	secret := "super-secret-strata-api-key-0123456789"
	psOut := strings.Join([]string{
		`111|C:\Python311\python.exe|"C:\Python311\python.exe" -m unittest`,
		`222|C:\Strata-Q4\terminal\0.1.75.2\python\python.exe|"C:\Strata-Q4\terminal\current\python\python.exe" -m serve.server --engine strata --api-key ` + secret,
	}, "\n")
	msg, found := findStrataPythonOrphan(psOut)
	if !found {
		t.Fatal("expected Strata python.exe to be detected")
	}
	if !strings.Contains(msg, "222") || !strings.Contains(msg, "python.exe") {
		t.Fatalf("expected PID and process name in message, got %q", msg)
	}
	if strings.Contains(msg, secret) || strings.Contains(msg, "--api-key") {
		t.Fatalf("command line / API key leaked in message: %q", msg)
	}

	if msg, found := findStrataPythonOrphan(`111|C:\Python311\python.exe|"C:\Python311\python.exe" -m unittest`); found {
		t.Fatalf("unrelated python.exe falsely flagged: %q", msg)
	}
}
