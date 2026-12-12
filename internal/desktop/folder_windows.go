//go:build windows

package desktop

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// PickFolder — системный диалог выбора папки на ПК (§12.3 спецификации v3).
// IFileOpenDialog с FOS_PICKFOLDERS в отдельном потоке ОС с COM, владелец — скрытое окно
// WS_EX_TOPMOST, чтобы диалог появился поверх браузера; нет IFileOpenDialog — SHBrowseForFolderW от «Этот компьютер».
// Показываются только локальные диски: переход в сеть, на UNC и сетевой диск запрещён обработчиком событий диалога,
// выбор такой папки не закрывает диалог, а результат вне локального диска — ошибка. start — начальная папка, если она
// на локальном диске. Возвращает путь или "" при отмене. Отмена ctx (клиент оборвал запрос) закрывает окно, как
// «Отмена»: функция ждёт завершения потока диалога (сколько потребуется) и возвращает ошибку ctx. Процесс не
// запускается: это окно самого хоста, Job Object не затрагивается.
func PickFolder(ctx context.Context, start string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	type result struct {
		path string
		err  error
	}
	done := make(chan result, 1)
	tid := make(chan uint32, 1)
	go func() {
		// Поток не возвращается в пул: Go завершит его вместе с горутиной, а с ним — окна и COM этого потока.
		runtime.LockOSThread()
		tid <- windows.GetCurrentThreadId()
		p, err := runDialog(start)
		done <- result{p, err}
	}()
	thread := <-tid
	select {
	case r := <-done:
		return r.path, r.err
	case <-ctx.Done():
	}
	// Возврат — только когда поток диалога завершился: до этого вызывающий (Controller.BrowseFolder) держит признак
	// открытого диалога, и второй запрос получает dialog_open, а не второе окно.
	deadline := time.Now().Add(dialogCloseWait)
	for {
		closeDialogs(thread)
		every := 100 * time.Millisecond
		if time.Now().After(deadline) {
			every = time.Second // оболочка медлит: окно закрывается реже, ожидание продолжается
		}
		select {
		case <-done: // выбор, сделанный в последний момент, отбрасывается
			return "", ctx.Err()
		case <-time.After(every):
		}
	}
}

// dialogCloseWait — сколько PickFolder после обрыва запроса закрывает окно каждые 100 мс; дальше — раз в секунду.
var dialogCloseWait = 30 * time.Second

// runDialog и closeDialogs — диалог в запертом потоке и его закрытие; тесты подменяют.
var (
	runDialog    = pickOnThread
	closeDialogs = closeThreadDialogs
)

var errNotLocal = errors.New("the chosen folder is not on a local disk")

var (
	ole32      = windows.NewLazySystemDLL("ole32.dll")
	shell32    = windows.NewLazySystemDLL("shell32.dll")
	user32     = windows.NewLazySystemDLL("user32.dll")
	coCreate   = ole32.NewProc("CoCreateInstance")
	coFree     = ole32.NewProc("CoTaskMemFree")
	shItem     = shell32.NewProc("SHCreateItemFromParsingName")
	shBrowse   = shell32.NewProc("SHBrowseForFolderW")
	shPathOf   = shell32.NewProc("SHGetPathFromIDListW")
	shSpecial  = shell32.NewProc("SHGetSpecialFolderLocation")
	createW    = user32.NewProc("CreateWindowExW")
	destroyW   = user32.NewProc("DestroyWindow")
	enumThread = user32.NewProc("EnumThreadWindows")
	className  = user32.NewProc("GetClassNameW")
	postMsg    = user32.NewProc("PostMessageW")

	clsidFileOpenDialog  = windows.GUID{Data1: 0xDC1C5A9C, Data2: 0xE88A, Data3: 0x4DDE, Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7}}
	iidIFileOpenDialog   = windows.GUID{Data1: 0xD57C7288, Data2: 0xD4AD, Data3: 0x4768, Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60}}
	iidIShellItem        = windows.GUID{Data1: 0x43826D1E, Data2: 0xE718, Data3: 0x42EE, Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE}}
	iidIUnknown          = windows.GUID{Data1: 0x00000000, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidIFileDialogEvents = windows.GUID{Data1: 0x973510DB, Data2: 0x7D7F, Data3: 0x452B, Data4: [8]byte{0x89, 0x75, 0x74, 0xA8, 0x58, 0x28, 0xD3, 0x54}}
)

const (
	fosPickFolders     = 0x20
	fosForceFileSystem = 0x40
	sigdnFileSysPath   = 0x80058000
	sigdnDesktopParse  = 0x80028000
	hrCancelled        = 0x800704C7 // HRESULT_FROM_WIN32(ERROR_CANCELLED)
	hrNoInterface      = 0x80004002
	hrAccessDenied     = 0x80070005
	sFalse             = 1
	wsExTopmost        = 0x8
	wsExToolWindow     = 0x80
	wsPopup            = 0x80000000
	clsctxInprocServer = 0x1
	wmClose            = 0x10
	csidlDrives        = 0x11
	bifReturnOnlyFS    = 0x1
	bifDontGoBelowDom  = 0x2
	bifNewDialogStyle  = 0x40
	bifNoNewFolder     = 0x200
)

// Номера методов в таблицах COM (IUnknown — 0–2).
const (
	mShow             = 3  // IModalWindow::Show
	mAdvise           = 7  // IFileDialog::Advise
	mUnadvise         = 8  // IFileDialog::Unadvise
	mSetOptions       = 9  // IFileDialog::SetOptions
	mGetOptions       = 10 // IFileDialog::GetOptions
	mSetFolder        = 12 // IFileDialog::SetFolder
	mGetResult        = 20 // IFileDialog::GetResult
	mItemDisplayName  = 5  // IShellItem::GetDisplayName
	mUnknownRelease   = 2
	dialogWindowClass = "#32770"
)

// comObj — объект COM: первое поле — указатель на таблицу методов.
type comObj struct{ vtbl unsafe.Pointer }

// method — адрес метода idx объекта obj. Вызов — прямо syscall.SyscallN(method(o, i), uintptr(unsafe.Pointer(o)), …):
// по правилам unsafe (п. 4) указатель становится uintptr только в списке аргументов SyscallN, иначе рост стека мог бы
// перенести out-переменную до вызова и COM записал бы по старому адресу.
func method(obj *comObj, idx int) uintptr {
	return *(*uintptr)(unsafe.Add(obj.vtbl, idx*int(unsafe.Sizeof(uintptr(0)))))
}

// hresult — первый результат SyscallN (HRESULT метода COM).
func hresult(r, _ uintptr, _ syscall.Errno) uintptr { return r }

func release(obj *comObj) {
	syscall.SyscallN(method(obj, mUnknownRelease), uintptr(unsafe.Pointer(obj)))
}

// driveTypeOf — тип тома по корню "X:\" (windows.GetDriveType); тесты подменяют.
var driveTypeOf = func(root string) uint32 {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return windows.DRIVE_UNKNOWN
	}
	return windows.GetDriveType(p)
}

// localFolder — путь на букве локального несъёмного или съёмного диска ("X:\…"), как PV10; UNC, \\?\, сетевой диск и
// относительный путь — нет.
func localFolder(p string) bool {
	if len(p) < 3 || p[1] != ':' || p[2] != '\\' {
		return false
	}
	c := p[0] | 0x20
	if c < 'a' || c > 'z' {
		return false
	}
	switch driveTypeOf(strings.ToUpper(p[:1]) + `:\`) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE:
		return true
	}
	return false
}

// networkName — разбираемое имя папки ведёт в сеть: UNC или папка «Сеть» (и «Сетевое окружение» старых систем).
func networkName(name string) bool {
	u := strings.ToUpper(name)
	return strings.HasPrefix(u, `\\`) || strings.Contains(u, "F02C1A0D-BE21-4350-88B0-7367FC96EF3C") ||
		strings.Contains(u, "208D2C60-3AEA-1069-A2D7-08002B30309D")
}

// displayName — имя элемента оболочки вида sigdn; false — у элемента нет такого имени.
func displayName(item *comObj, sigdn uint32) (string, bool) {
	var name *uint16
	if hr := hresult(syscall.SyscallN(method(item, mItemDisplayName), uintptr(unsafe.Pointer(item)), uintptr(sigdn),
		uintptr(unsafe.Pointer(&name)))); hr != 0 || name == nil {
		return "", false
	}
	defer coFree.Call(uintptr(unsafe.Pointer(name)))
	return windows.UTF16PtrToString(name), true
}

// allowedFolder — можно ли перейти в папку item: не сеть, а путь файловой системы — только на локальном диске.
// Виртуальные папки без пути (Этот компьютер, библиотеки) разрешены: их содержимое проверяется при переходе дальше.
func allowedFolder(item *comObj) bool {
	if name, ok := displayName(item, sigdnDesktopParse); ok && networkName(name) {
		return false
	}
	if p, ok := displayName(item, sigdnFileSysPath); ok {
		return localFolder(p)
	}
	return true
}

// dialogEvents — IFileDialogEvents (статический объект: диалог один на процесс, счётчик ссылок не нужен).
type dialogEvents struct {
	vtbl *[10]uintptr
}

var (
	eventsOnce sync.Once
	eventsVtbl [10]uintptr
	events     dialogEvents
)

func dialogEventsObj() *dialogEvents {
	eventsOnce.Do(func() {
		eventsVtbl = [10]uintptr{
			// QueryInterface: ppv — слот в памяти вызывающего; запись — числом, без барьера записи указателя Go.
			syscall.NewCallback(func(this *dialogEvents, riid *windows.GUID, ppv *uintptr) uintptr {
				if *riid == iidIUnknown || *riid == iidIFileDialogEvents {
					*ppv = uintptr(unsafe.Pointer(&events)) // this — это events: глобальная переменная, адрес не меняется
					return 0
				}
				*ppv = 0
				return hrNoInterface
			}),
			syscall.NewCallback(func(this *dialogEvents) uintptr { return 1 }), // AddRef
			syscall.NewCallback(func(this *dialogEvents) uintptr { return 1 }), // Release
			syscall.NewCallback(func(this *dialogEvents, dlg *comObj) uintptr { // OnFileOk: выбор вне локального диска — диалог остаётся
				var item *comObj
				if hr := hresult(syscall.SyscallN(method(dlg, mGetResult), uintptr(unsafe.Pointer(dlg)),
					uintptr(unsafe.Pointer(&item)))); hr != 0 || item == nil {
					return 0
				}
				defer release(item)
				if p, ok := displayName(item, sigdnFileSysPath); ok && !localFolder(p) {
					return sFalse
				}
				return 0
			}),
			syscall.NewCallback(func(this *dialogEvents, dlg, folder *comObj) uintptr { // OnFolderChanging
				if folder != nil && !allowedFolder(folder) {
					return hrAccessDenied
				}
				return 0
			}),
			syscall.NewCallback(func(this *dialogEvents, dlg *comObj) uintptr { return 0 }),             // OnFolderChange
			syscall.NewCallback(func(this *dialogEvents, dlg *comObj) uintptr { return 0 }),             // OnSelectionChange
			syscall.NewCallback(func(this *dialogEvents, dlg, item, resp *comObj) uintptr { return 0 }), // OnShareViolation
			syscall.NewCallback(func(this *dialogEvents, dlg *comObj) uintptr { return 0 }),             // OnTypeChange
			syscall.NewCallback(func(this *dialogEvents, dlg, item, resp *comObj) uintptr { return 0 }), // OnOverwrite
		}
		events.vtbl = &eventsVtbl
	})
	return &events
}

// pickOnThread — диалог в текущем (запертом) потоке ОС.
func pickOnThread(start string) (string, error) {
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); err != nil {
		return "", fmt.Errorf("CoInitializeEx: %w", err)
	}
	defer windows.CoUninitialize()

	cls, _ := windows.UTF16PtrFromString("STATIC")
	title, _ := windows.UTF16PtrFromString("locallm-host folder dialog owner")
	owner, _, e := createW.Call(wsExTopmost|wsExToolWindow, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)),
		wsPopup, 0, 0, 0, 0, 0, 0, 0, 0)
	if owner == 0 {
		return "", fmt.Errorf("CreateWindowExW: %v", e)
	}
	defer destroyW.Call(owner)

	var dlg *comObj
	if hr, _, _ := coCreate.Call(uintptr(unsafe.Pointer(&clsidFileOpenDialog)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIFileOpenDialog)), uintptr(unsafe.Pointer(&dlg))); hr != 0 || dlg == nil {
		return browseFallback(owner)
	}
	defer release(dlg)

	var opts uint32
	if hr := hresult(syscall.SyscallN(method(dlg, mGetOptions), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&opts)))); hr != 0 {
		return "", fmt.Errorf("GetOptions: 0x%08X", uint32(hr))
	}
	if hr := hresult(syscall.SyscallN(method(dlg, mSetOptions), uintptr(unsafe.Pointer(dlg)),
		uintptr(opts|fosPickFolders|fosForceFileSystem))); hr != 0 {
		return "", fmt.Errorf("SetOptions: 0x%08X", uint32(hr))
	}
	var cookie uint32
	if hr := hresult(syscall.SyscallN(method(dlg, mAdvise), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(dialogEventsObj())),
		uintptr(unsafe.Pointer(&cookie)))); hr != 0 {
		return "", fmt.Errorf("Advise: 0x%08X", uint32(hr))
	}
	defer syscall.SyscallN(method(dlg, mUnadvise), uintptr(unsafe.Pointer(dlg)), uintptr(cookie))
	if localFolder(start) {
		sp, err := windows.UTF16PtrFromString(start)
		var item *comObj
		if err == nil {
			if hr, _, _ := shItem.Call(uintptr(unsafe.Pointer(sp)), 0, uintptr(unsafe.Pointer(&iidIShellItem)),
				uintptr(unsafe.Pointer(&item))); hr == 0 && item != nil {
				syscall.SyscallN(method(dlg, mSetFolder), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(item)))
				release(item)
			}
		}
	}
	hr := hresult(syscall.SyscallN(method(dlg, mShow), uintptr(unsafe.Pointer(dlg)), owner))
	if uint32(hr) == hrCancelled {
		return "", nil
	}
	if hr != 0 {
		return "", fmt.Errorf("Show: 0x%08X", uint32(hr))
	}
	var item *comObj
	if hr := hresult(syscall.SyscallN(method(dlg, mGetResult), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&item)))); hr != 0 || item == nil {
		return "", fmt.Errorf("GetResult: 0x%08X", uint32(hr))
	}
	defer release(item)
	p, ok := displayName(item, sigdnFileSysPath)
	if !ok || p == "" {
		return "", errors.New("the chosen item has no file system path")
	}
	if !localFolder(p) {
		return "", errNotLocal
	}
	return p, nil
}

// browseInfo — BROWSEINFOW.
type browseInfo struct {
	owner       uintptr
	root        uintptr
	displayName *uint16
	title       *uint16
	flags       uint32
	callback    uintptr
	lParam      uintptr
	image       int32
}

// browseFallback — SHBrowseForFolderW с корнем «Этот компьютер» (без сети); путь — только на локальном диске.
func browseFallback(owner uintptr) (string, error) {
	var root uintptr
	if hr, _, _ := shSpecial.Call(owner, csidlDrives, uintptr(unsafe.Pointer(&root))); hr != 0 {
		root = 0
	} else {
		defer coFree.Call(root)
	}
	buf := make([]uint16, windows.MAX_PATH)
	bi := browseInfo{owner: owner, root: root, displayName: &buf[0],
		flags: bifReturnOnlyFS | bifDontGoBelowDom | bifNewDialogStyle | bifNoNewFolder}
	pidl, _, _ := shBrowse.Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return "", nil // отмена
	}
	defer coFree.Call(pidl)
	path := make([]uint16, 32768)
	if ok, _, _ := shPathOf.Call(pidl, uintptr(unsafe.Pointer(&path[0]))); ok == 0 {
		return "", errors.New("the chosen item has no file system path")
	}
	p := windows.UTF16ToString(path)
	if !localFolder(p) {
		return "", errNotLocal
	}
	return p, nil
}

var (
	closeOnce sync.Once
	closeCB   uintptr
)

// closeThreadDialogs — WM_CLOSE каждому окну диалога (#32770) потока thread: для диалога это «Отмена». Скрытое окно-
// владелец (STATIC) не трогается — его уничтожает сам поток.
func closeThreadDialogs(thread uint32) {
	closeOnce.Do(func() {
		closeCB = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
			buf := make([]uint16, 64)
			n, _, _ := className.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			if n > 0 && windows.UTF16ToString(buf[:n]) == dialogWindowClass {
				postMsg.Call(hwnd, wmClose, 0, 0)
			}
			return 1
		})
	})
	enumThread.Call(uintptr(thread), closeCB, 0)
}
