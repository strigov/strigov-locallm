package supervisor

import (
	"reflect"
	"testing"

	"github.com/strigov/strigov-locallm/internal/config"
)

// §6.8 спецификации v2: буферы удалённых имён забываются, буфер работающего процесса — нет.
func TestSupervisorForgetLogs(t *testing.T) {
	s := New(&config.Config{Llama: config.Llama{LogLines: 100}}, nil)
	for _, id := range []string{"a", "b", "c"} {
		s.bufs[id] = newRingBuffer(100)
		s.bufs[id].Add("line " + id)
	}
	s.last = "b"
	s.cur = &proc{model: "c"}
	s.ForgetLogs([]string{"b", "c", "zzz"})
	if _, ok := s.Logs("b", 10); ok {
		t.Fatal("b kept")
	}
	if _, ok := s.Logs("", 10); ok {
		t.Fatal("last model kept")
	}
	if l, ok := s.Logs("c", 10); !ok || !reflect.DeepEqual(l, []string{"line c"}) {
		t.Fatalf("running c: %q %v", l, ok)
	}
	if _, ok := s.Logs("a", 10); !ok {
		t.Fatal("a forgotten")
	}
}

// Q17: LogsOf отдаёт вместе с хвостом имя буфера и вид процесса, писавшего его последним; "" — последняя
// запускавшаяся модель, и после её выгрузки тоже.
func TestSupervisorLogsOfKind(t *testing.T) {
	s := New(&config.Config{Llama: config.Llama{LogLines: 100}}, nil)
	s.bufs["f"] = newRingBuffer(100)
	s.bufs["f"].Add("engine line")
	s.bufs["f"].kind = config.KindStrata
	s.bufs["a"] = newRingBuffer(100)
	s.bufs["a"].kind = config.KindLlama
	s.last = "f"
	name, kind, lines, ok := s.LogsOf("", 10)
	if !ok || name != "f" || kind != config.KindStrata || !reflect.DeepEqual(lines, []string{"engine line"}) {
		t.Fatalf("LogsOf(\"\"): %q %q %q %v", name, kind, lines, ok)
	}
	if name, kind, _, ok := s.LogsOf("a", 10); !ok || name != "a" || kind != config.KindLlama {
		t.Fatalf("LogsOf(a): %q %q %v", name, kind, ok)
	}
	if name, kind, _, ok := s.LogsOf("zzz", 10); ok || name != "zzz" || kind != "" {
		t.Fatalf("LogsOf(zzz): %q %q %v", name, kind, ok)
	}
}
