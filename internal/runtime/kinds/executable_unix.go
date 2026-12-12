//go:build darwin || linux

package kinds

import (
	"os"
	"syscall"
)

const LlamaExe = "llama-server"

// IsExecutable допускает ссылки Homebrew, проверяя тип и право запуска у цели ссылки.
func IsExecutable(path string) bool {
	const xOK = 1 // POSIX X_OK
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 && syscall.Access(path, xOK) == nil
}
