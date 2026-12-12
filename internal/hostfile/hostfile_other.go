//go:build !windows && !darwin && !linux

// Package hostfile — правило П1 записи в служебные папки хоста; заглушка
// для сборки платформенно-независимых пакетов.
package hostfile

// Own — заглушка: вне Windows ничего не переименовывает.
func Own(string) (string, error) { return "", nil }

// OwnAs — заглушка: вне Windows ничего не переименовывает.
func OwnAs(string, string) (string, error) { return "", nil }

// PreserveAs — заглушка: вне Windows ничего не переименовывает.
func PreserveAs(string, string) (string, error) { return "", nil }

// Info — заглушка: вне Windows у файла одно имя.
func Info(string) (uint32, bool, error) { return 1, false, nil }
