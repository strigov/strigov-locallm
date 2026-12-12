package logging

import (
	"os"
	"path/filepath"

	"github.com/strigov/strigov-locallm/internal/hostfile"
)

// OpenCrashFile открывает <dir>\crash.log на дозапись — туда runtime пишет панику или фатальную
// ошибку со стеком (debug.SetCrashOutput). Рост ограничен: если файл уже больше maxBytes,
// он становится crash.1.log (прежний crash.1.log удаляется), так что файлов не больше двух.
// П1 (§6.2): crash.log и заменяемый crash.1.log с несколькими именами не дописываются и не заменяются, а уходят в
// .user-<UTC>.bak (hostfile.Own); пути .bak возвращаются для предупреждения в журнал.
func OpenCrashFile(dir string, maxBytes int64) (*os.File, []string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	var preserved []string
	own := func(p string) error {
		bak, err := hostfile.Own(p)
		if bak != "" {
			preserved = append(preserved, bak)
		}
		return err
	}
	p := filepath.Join(dir, "crash.log")
	if err := own(p); err != nil {
		return nil, preserved, err
	}
	if st, err := os.Stat(p); err == nil && st.Size() > maxBytes {
		old := filepath.Join(dir, "crash.1.log")
		if own(old) == nil {
			_ = os.Rename(p, old) // не вышло — пишем дальше в тот же файл
		}
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	return f, preserved, err
}
