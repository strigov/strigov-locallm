package kinds

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Виды рантаймов (§5.2).
const (
	KindLlama  = "llama"
	KindStrata = "strata"
)

// Probe — что хост узнал о папке (§4.3).
type Probe struct {
	Kind      string // "" — не рантайм
	Dir       string // канонический путь
	Version   string // strata: первая строка terminal\current\VERSION; llama: ""
	Available bool
	Problem   string // почему недоступен; без значений путей вне Dir
}

// Пути внутри папки Strata (§5.2).
var (
	strataCurrent = filepath.Join("terminal", "current")
	strataPython  = filepath.Join("terminal", "current", "python", "python.exe")
	strataServer  = filepath.Join("terminal", "current", "serve", "server.py")
	strataVersion = filepath.Join("terminal", "current", "VERSION")
)

const outsideProblem = `terminal\current leads outside the runtime folder`

// Detect распознаёт папку рантайма (§5.2): в Windows сначала Strata, затем llama. Папка,
// которая не подошла ни под один вид, даёт Kind == "". canonical — окончательный путь (config.Canonical).
func Detect(dir string, canonical func(string) (string, error)) Probe {
	root, problem := folder(dir, canonical)
	if problem != "" {
		return Probe{Dir: root, Problem: problem}
	}
	var strataProblem string
	if runtime.GOOS == "windows" {
		strataProblem = strataCheck(root, canonical)
		if strataProblem == "" {
			return Probe{Kind: KindStrata, Dir: root, Version: version(root, canonical), Available: true}
		}
	}
	if IsExecutable(filepath.Join(root, LlamaExe)) {
		return Probe{Kind: KindLlama, Dir: root, Available: true}
	}
	if runtime.GOOS != "windows" {
		return Probe{Dir: root, Problem: "no executable " + LlamaExe + " in the folder"}
	}
	if strataProblem == outsideProblem {
		return Probe{Dir: root, Problem: strataProblem}
	}
	return Probe{Dir: root, Problem: "no " + LlamaExe + " and no Strata terminal in the folder"}
}

// Check — доступность зарегистрированного рантайма вида kind в папке dir (exe — имя программы llama) и причина.
// Папку llama Check не разрешает через canonical: доверенная UNC-папка проверяется только по файлу программы (§5.2).
func Check(kind, dir, exe string, canonical func(string) (string, error)) (bool, string) {
	if kind == KindLlama {
		st, err := os.Stat(dir)
		switch {
		case err != nil:
			return false, "folder does not exist"
		case !st.IsDir():
			return false, "not a folder"
		}
		if exe == "" {
			exe = LlamaExe
		}
		if runtime.GOOS != "windows" {
			// Как и в argv[0], link/.. — родитель цели ссылки. filepath.Join свернул бы его заранее.
			if !IsExecutable(strings.TrimRight(dir, "/") + "/" + exe) {
				return false, exe + " missing or not executable in the runtime folder"
			}
		} else if !IsExecutable(filepath.Join(filepath.Clean(dir), exe)) {
			return false, exe + " not found in the runtime folder"
		}
		return true, ""
	}
	if kind == KindStrata && runtime.GOOS != "windows" {
		return false, "Strata requires Windows"
	}
	root, problem := folder(dir, canonical)
	if problem != "" {
		return false, problem
	}
	if kind != KindStrata {
		return false, "unknown runtime kind"
	}
	if p := strataCheck(root, canonical); p != "" {
		return false, p
	}
	return true, ""
}

// folder — канонический путь существующей папки или причина.
func folder(dir string, canonical func(string) (string, error)) (string, string) {
	st, err := os.Stat(dir)
	if err != nil {
		return filepath.Clean(dir), "folder does not exist"
	}
	if !st.IsDir() {
		return filepath.Clean(dir), "not a folder"
	}
	root, err := canonical(dir)
	if err != nil {
		return filepath.Clean(dir), "folder cannot be opened"
	}
	return root, ""
}

func regularFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// inside — канонический путь p лежит внутри канонического root.
func inside(root, p string, canonical func(string) (string, error)) bool {
	c, err := canonical(p)
	if err != nil {
		return false
	}
	prefix := strings.TrimRight(root, `\`) + `\`
	return len(c) > len(prefix) && strings.EqualFold(c[:len(prefix)], prefix)
}

// strataCheck — "" или причина, по которой папка не рантайм strata. Junction terminal\current разрешается: он сам
// (рабочий каталог запуска) и оба файла должны лежать внутри папки.
func strataCheck(root string, canonical func(string) (string, error)) string {
	for _, rel := range []string{strataPython, strataServer} {
		if !regularFile(filepath.Join(root, rel)) {
			return rel + " not found in the runtime folder"
		}
	}
	for _, rel := range []string{strataCurrent, strataPython, strataServer} {
		if !inside(root, filepath.Join(root, rel), canonical) {
			return outsideProblem
		}
	}
	return ""
}

// version — первая строка terminal\current\VERSION: не длиннее 64 байт, только печатные символы; иначе "".
func version(root string, canonical func(string) (string, error)) string {
	p := filepath.Join(root, strataVersion)
	if !regularFile(p) || !inside(root, p, canonical) {
		return ""
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	line, err := bufio.NewReader(io.LimitReader(f, 4096)).ReadString('\n')
	if err != nil && err != io.EOF {
		return ""
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r") // только разделитель строки
	if line == "" || len(line) > 64 || !utf8.ValidString(line) {
		return ""
	}
	for _, r := range line {
		if !unicode.IsPrint(r) {
			return ""
		}
	}
	return line
}
