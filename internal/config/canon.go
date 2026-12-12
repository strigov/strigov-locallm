package config

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/strigov/strigov-locallm/internal/hostfile"
)

// RootsKey — ключ набора корней для объединения одновременных обходов (gguf.Scanner, runtime.RunScanner): канонические
// пути через NUL. Регистр не сводится: Canonical уже даёт регистр с диска, а папка с учётом регистра (Windows это
// умеет) — другой набор файлов. Путь, который не раскрывается, — очищенный, как записан.
func RootsKey(roots []string) string {
	parts := make([]string, len(roots))
	for i, r := range roots {
		if c, err := Canonical(r); err == nil {
			parts[i] = c
		} else {
			parts[i] = filepath.Clean(r)
		}
	}
	return strings.Join(parts, "\x00")
}

// HostRunDir — каталог run хоста для конфига cfgPath (<каталог locallm.yaml>\run).
func HostRunDir(cfgPath string) string {
	if cfgPath == "" {
		return ""
	}
	if abs, err := filepath.Abs(cfgPath); err == nil {
		cfgPath = abs
	}
	return filepath.Join(filepath.Dir(cfgPath), "run")
}

// hostDir — служебная папка и глубина обхода её файлов (Q22): run — файлы в run и в run\<ключ>\ (2), logging.dir —
// только его файлы (host.log, crash.log, журналы движка; 1).
type hostDir struct {
	dir   string
	depth int
}

// hostDirsWalk — служебные папки хоста для конфига c (§6.2): каталог run и папка журналов logging.dir с глубиной
// обхода для hostDirSource. Исходные файлы моделей (run-конфиг Strata, файлы списков смещений) не могут лежать в них.
func hostDirsWalk(c *Config) []hostDir {
	return []hostDir{{HostRunDir(c.Path), 2}, {c.Logging.Dir, 1}}
}

// InsideHostDir — лежит ли path внутри одной из служебных папок dirs (PathInsideDir).
func InsideHostDir(path string, dirs []string) bool {
	for _, d := range dirs {
		if PathInsideDir(path, d) {
			return true
		}
	}
	return false
}

// hostDirSource — исходный файл модели нельзя принять (§6.2, Q22): он внутри служебной папки (InsideHostDir) или у
// него несколько имён (жёсткая ссылка) и одно из них — файл служебной папки (ограниченный обход по глубине dirs).
// Число имён и идентичность берутся у разрешённого целевого файла: исходник — символьная ссылка вне служебных папок
// на файл, другое имя которого лежит в служебной папке, — тоже отказ. Содержимое файла не читается.
func hostDirSource(path string, dirs []hostDir) bool {
	for _, d := range dirs {
		if PathInsideDir(path, d.dir) {
			return true
		}
	}
	target, err := Canonical(path) // цель ссылки (ссылки раскрыты)
	if err != nil {
		return false
	}
	links, _, err := hostfile.Info(target)
	if err != nil || links <= 1 {
		return false
	}
	src, err := os.Stat(target)
	if err != nil {
		return false
	}
	for _, d := range dirs {
		if d.dir != "" && sameFileUnder(d.dir, src, d.depth) {
			return true
		}
	}
	return false
}

// sameFileUnder — есть ли среди файлов dir до глубины depth (1 — только файлы dir) файл, совпадающий с src по
// идентичности (os.SameFile). Ссылки на каталоги (junction, symlink) не раскрываются.
func sameFileUnder(dir string, src os.FileInfo, depth int) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		switch {
		case e.Type()&(os.ModeSymlink|os.ModeIrregular) != 0:
			continue
		case e.IsDir():
			if depth > 1 && sameFileUnder(p, src, depth-1) {
				return true
			}
		default:
			if fi, err := os.Stat(p); err == nil && os.SameFile(fi, src) {
				return true
			}
		}
	}
	return false
}

// PathInsideDir сравнивает каталог dir с самим path и его предками по файловой идентичности (os.SameFile).
// Также проверяет предков по каноническому пути на случай ссылки или junction внутрь dir.
func PathInsideDir(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	dirFI, err := os.Stat(dir)
	if err != nil {
		// П2 (Q18): папки ещё нет — сравнение нормализованных канонических путей.
		return withinPath(looseCanonical(path), looseCanonical(dir))
	}
	if !dirFI.IsDir() {
		return false
	}
	if abs, err := absolutePath(path); err == nil {
		path = abs
	} else {
		path = filepath.Clean(path)
	}
	if walkAncestorsSameFile(path, dirFI) {
		return true
	}
	// Если предок является junction/симлинком внутрь dir, лексический filepath.Dir обходит его родителя мимо dir;
	// поэтому проверяем и предков канонического пути первого существующего звена.
	for cur := path; ; {
		if _, err := os.Stat(cur); err == nil {
			if canon, err := Canonical(cur); err == nil && !pathEqual(canon, cur) {
				return walkAncestorsSameFile(canon, dirFI)
			}
			return false
		}
		parent := parentPath(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

// looseCanonical — канонический путь первого существующего предка p (Canonical) с дописанным остатком: путь к ещё
// не созданному файлу или папке в нормализованном виде.
func looseCanonical(p string) string {
	if abs, err := absolutePath(p); err == nil {
		p = abs
	} else {
		p = filepath.Clean(p)
	}
	var rest []string
	for cur := p; ; {
		if c, err := Canonical(cur); err == nil {
			return filepath.Join(append([]string{c}, rest...)...)
		}
		parent := parentPath(cur)
		if parent == cur {
			return p
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

func walkAncestorsSameFile(p string, dirFI os.FileInfo) bool {
	for cur := filepath.Clean(p); ; {
		if fi, err := os.Stat(cur); err == nil && os.SameFile(fi, dirFI) {
			return true
		}
		parent := parentPath(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}
