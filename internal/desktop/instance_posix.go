//go:build darwin || linux

package desktop

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func InstanceName(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	sum := sha256.Sum256([]byte(filepath.Clean(path)))
	return "locallm-host-" + hex.EncodeToString(sum[:8])
}

// The second invocation can only ask the owner to open its local panel.
// Neither the panel URL nor the OTP travels over this socket.
type Instance struct {
	path     string
	lock     *os.File
	listener net.Listener
	once     sync.Once
}

func AcquireInstance(name string) (*Instance, bool, error) {
	// A short, user-private path also fits macOS sockaddr_un with a long home directory.
	dir := fmt.Sprintf("/tmp/locallm-%d", os.Getuid())
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, false, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, false, err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return nil, false, errors.New("unsafe locallm socket directory")
	}
	base := filepath.Join(dir, filepath.Base(name))
	f, err := os.OpenFile(base+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, false, err
	}
	i := &Instance{path: base + ".sock"}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return i, false, nil
		}
		return nil, false, err
	}
	i.lock = f
	// The kernel releases the lock on crash, but a socket file can remain.
	if st, err := os.Lstat(i.path); err == nil && st.Mode()&os.ModeSocket != 0 {
		_ = os.Remove(i.path)
	}
	i.listener, err = net.Listen("unix", i.path)
	if err != nil {
		i.Close()
		return nil, false, err
	}
	return i, true, nil
}

func (i *Instance) Serve(show func()) {
	for {
		conn, err := i.listener.Accept()
		if err != nil {
			return
		}
		show()
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_, _ = conn.Write([]byte{1})
		conn.Close()
	}
}

func (i *Instance) Ask(wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("unix", i.path, time.Until(deadline))
		if err != nil {
			time.Sleep(25 * time.Millisecond)
			continue
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(deadline)
		var reply [1]byte
		n, _ := conn.Read(reply[:])
		return n == 1 && reply[0] == 1
	}
	return false
}

func (i *Instance) Close() {
	i.once.Do(func() {
		if i.listener != nil {
			i.listener.Close()
		}
		if i.lock != nil {
			i.lock.Close()
		}
	})
}
