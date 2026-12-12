//go:build windows || darwin || linux

package hostfile

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// П1: файл с одним именем не трогается; файл с двумя именами (жёсткая ссылка) переименовывается в .user-<UTC>.bak,
// другое имя цело; файла нет — ничего.
func TestOwn(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "host.log")
	if bak, err := Own(p); err != nil || bak != "" {
		t.Fatalf("missing: %q %v", bak, err)
	}
	if err := os.WriteFile(p, []byte("log"), 0o600); err != nil {
		t.Fatal(err)
	}
	if bak, err := Own(p); err != nil || bak != "" {
		t.Fatalf("single name: %q %v", bak, err)
	}
	src := filepath.Join(dir, "src.json")
	want := []byte(`[[1,false]]`)
	if err := os.WriteFile(src, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(src, p); err != nil {
		t.Fatal(err)
	}
	if n, _, err := Info(src); err != nil || n != 2 {
		t.Fatalf("links %d %v", n, err)
	}
	bak, err := Own(p)
	if err != nil || !strings.HasPrefix(bak, p+".user-") || !strings.HasSuffix(bak, ".bak") {
		t.Fatalf("linked: %q %v", bak, err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("name still taken: %v", err)
	}
	if got, err := os.ReadFile(src); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("source changed: %v %q", err, got)
	}
}
