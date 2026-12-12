//go:build windows

package desktop

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// §12.3: диалог показывает только локальные диски — путь на букве несъёмного или съёмного диска; UNC, сетевой диск,
// относительный путь и \\?\ — нет. Окно в тесте не открывается.
func TestPickFolderLocalOnly(t *testing.T) {
	prev := driveTypeOf
	t.Cleanup(func() { driveTypeOf = prev })
	driveTypeOf = func(root string) uint32 {
		switch root {
		case `C:\`:
			return windows.DRIVE_FIXED
		case `E:\`:
			return windows.DRIVE_REMOVABLE
		case `Z:\`:
			return windows.DRIVE_REMOTE
		case `R:\`:
			return windows.DRIVE_CDROM
		}
		return windows.DRIVE_NO_ROOT_DIR
	}
	for p, want := range map[string]bool{
		`C:\`: true, `C:\Strata-Q4`: true, `c:\models\a b`: true, `E:\x`: true,
		`Z:\share`: false, `R:\`: false, `Q:\none`: false, `\\server\share`: false, `\\?\C:\x`: false, `C:`: false,
		`C:x`: false, `models`: false, ``: false, `C:/x`: false,
	} {
		if got := localFolder(p); got != want {
			t.Errorf("localFolder(%q) = %v, want %v", p, got, want)
		}
	}
	// Разбор имени папки при переходе в диалоге: сеть и UNC — запрет; виртуальные папки без пути (Этот компьютер) — можно.
	for name, want := range map[string]bool{
		`\\server`: true, `\\server\share\x`: true,
		`::{F02C1A0D-BE21-4350-88B0-7367FC96EF3C}`:      true,
		`::{f02c1a0d-be21-4350-88b0-7367fc96ef3c}\\srv`: true,
		`::{208D2C60-3AEA-1069-A2D7-08002B30309D}`:      true,
		`::{20D04FE0-3AEA-1069-A2D8-08002B30309D}`:      false,
		`C:\Users`: false,
	} {
		if got := networkName(name); got != want {
			t.Errorf("networkName(%q) = %v, want %v", name, got, want)
		}
	}
}

// Отменённый заранее контекст — ошибка без окна и потока.
func TestPickFolderCancelledBeforeOpen(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if p, err := PickFolder(ctx, `C:\`); !errors.Is(err, context.Canceled) || p != "" {
		t.Fatalf("%q, %v", p, err)
	}
}

// Q7 (правила unsafe, п. 4): указатель становится uintptr только прямо в списке аргументов syscall.SyscallN или
// LazyProc.Call (//go:uintptrescapes). Обёртка с ...uintptr получала бы адрес out-переменной, которую рост стека
// успевает перенести до системного вызова.
func TestPickFolderPointerConversions(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "folder_windows.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	isPtrToUintptr := func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) != 1 {
			return false
		}
		if id, ok := c.Fun.(*ast.Ident); !ok || id.Name != "uintptr" {
			return false
		}
		in, ok := c.Args[0].(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := in.Fun.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "Pointer" && fmt.Sprint(sel.X) == "unsafe"
	}
	allowedCall := func(c *ast.CallExpr) bool {
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		return (sel.Sel.Name == "SyscallN" && fmt.Sprint(sel.X) == "syscall") || sel.Sel.Name == "Call"
	}
	// адрес переменной пакета (&events) не меняется: такое преобразование допустимо где угодно
	globals := map[string]bool{}
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.VAR {
			for _, sp := range g.Specs {
				for _, n := range sp.(*ast.ValueSpec).Names {
					globals[n.Name] = true
				}
			}
		}
	}
	static := func(n ast.Node) bool {
		u, ok := n.(*ast.CallExpr).Args[0].(*ast.CallExpr).Args[0].(*ast.UnaryExpr)
		if !ok || u.Op != token.AND {
			return false
		}
		id, ok := u.X.(*ast.Ident)
		return ok && globals[id.Name]
	}
	var stack []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if isPtrToUintptr(n) && !static(n) {
			parent, _ := stack[len(stack)-1].(*ast.CallExpr)
			if parent == nil || !allowedCall(parent) || !slices.Contains(parent.Args, n.(ast.Expr)) {
				t.Errorf("%s: uintptr(unsafe.Pointer(...)) outside a SyscallN or LazyProc.Call argument list", fset.Position(n.Pos()))
			}
		}
		stack = append(stack, n)
		return true
	})
}

// Q8: оболочка не закрыла окно и за dialogCloseWait — PickFolder не возвращается, пока поток диалога жив: иначе
// BrowseFolder отпустил бы признак занятого диалога, и следующий запрос открыл бы второе окно.
func TestPickFolderWaitsForDialogThread(t *testing.T) {
	prevRun, prevClose, prevWait := runDialog, closeDialogs, dialogCloseWait
	t.Cleanup(func() { runDialog, closeDialogs, dialogCloseWait = prevRun, prevClose, prevWait })
	alive, started := make(chan struct{}), make(chan struct{})
	var closes atomic.Int32
	runDialog = func(string) (string, error) {
		close(started)
		<-alive
		return `C:\late`, nil
	}
	closeDialogs = func(uint32) { closes.Add(1) }
	dialogCloseWait = 50 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	type res struct {
		p   string
		err error
	}
	out := make(chan res, 1)
	go func() {
		p, err := PickFolder(ctx, "")
		out <- res{p, err}
	}()
	<-started
	cancel()
	select {
	case r := <-out:
		t.Fatalf("returned while the dialog thread is alive: %q, %v", r.p, r.err)
	case <-time.After(400 * time.Millisecond):
	}
	if closes.Load() == 0 {
		t.Fatal("WM_CLOSE was not posted")
	}
	close(alive)
	select {
	case r := <-out:
		if r.p != "" || !errors.Is(r.err, context.Canceled) {
			t.Fatalf("%q, %v", r.p, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PickFolder did not return after the dialog thread ended")
	}
}
