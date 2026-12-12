package kinds

const LlamaExe = "llama-server.exe"

// IsExecutable проверяет обычный файл программы llama, как при определении папки рантайма.
func IsExecutable(path string) bool { return regularFile(path) }
