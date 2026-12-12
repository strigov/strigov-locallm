package fakeupstream

import (
	"encoding/json"
	"os"
)

// RecordEnv — переменная окружения с путём файла записи запусков (п. 14 F2): одна строка JSON на запуск.
const RecordEnv = "LOCALLM_FAKE_RECORD"

// RequestsEnv — переменная окружения режима llama с путём файла записи запросов POST: одна строка JSON
// {"pid", "method", "path"} на запрос (сквозной H35, F5).
const RequestsEnv = "LOCALLM_FAKE_REQUESTS"

// Record дописывает в файл path строку JSON {"exe": os.Executable(), "cwd": os.Getwd(), "pid": os.Getpid(),
// "args": args} — запись запуска поддельного рантайма для сквозных тестов.
func Record(path string, args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if args == nil {
		args = []string{}
	}
	return appendJSON(path, map[string]any{"exe": exe, "cwd": cwd, "pid": os.Getpid(), "args": args})
}

// appendJSON дописывает в файл path строку JSON v.
func appendJSON(path string, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
