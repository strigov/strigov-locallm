package kinds_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/strigov/strigov-locallm/internal/runtime/kinds"
)

const topoText = "run config needs several GPUs or card roles (%s); locallm-host runs one GPU"
const visionText = "run config puts the image encoder on another GPU (%s); locallm-host runs one GPU"

// cardCase — раскладка карт движка и кодировщика картинок (§6.3, «Фактические номера карт»). engine и encoder — номера,
// которые получат процессы (переменная CUDA_VISIBLE_DEVICES или HIP_VISIBLE_DEVICES; "" — не задана): их сверяет
// TestU9MatchesInstall с child_env и vision_env установки.
type cardCase struct {
	name            string
	cfg             obj
	wantKey         string // "" — допустимо
	engine, encoder string
}

// qfnVision — раздел vision run-конфига QFN владельца (кодировщик на процессоре).
var qfnVision = obj{"exe": `C:\Strata-QFN\components\engine\strata-vision.exe`, "mmproj": `C:\Strata-QFN\models\mmproj.gguf`,
	"model": `C:\Strata-QFN\models\m.gguf`, "gpu": false, "max_tokens": 300, "threads": 8}

var cardCases = []cardCase{
	{"encoder on another card", obj{"gpu": 0, "vision": obj{"gpu": true, "cuda_device": 1}}, "vision.cuda_device", "0", "1"},
	{"encoder on the engine card", obj{"gpu": 0, "vision": obj{"gpu": true, "cuda_device": 0}}, "", "0", "0"},
	{"encoder without own card", obj{"gpu": 0, "vision": obj{"gpu": true}}, "", "0", "0"},
	{"encoder env picks a card", obj{"gpu": 0, "vision": obj{"gpu": true, "env": obj{"CUDA_VISIBLE_DEVICES": "1"}}}, "vision.env.CUDA_VISIBLE_DEVICES", "0", "1"},
	{"hip encoder inherits", obj{"backend": "hip", "gpu": 0, "vision": obj{"gpu": true}}, "", "0", "0"},
	{"QFN owner vision on CPU", obj{"gpu": 0, "vision": qfnVision}, "", "0", "0"},
	{"CPU encoder with own card", obj{"gpu": 0, "vision": obj{"gpu": false, "cuda_device": 1}}, "", "0", "1"},
	{"no gpu, encoder inherits", obj{"vision": obj{"gpu": true}}, "", "", ""},
	{"no gpu, encoder own card", obj{"vision": obj{"gpu": true, "cuda_device": 0}}, "gpu", "", "0"},
	{"string card", obj{"gpu": "1", "vision": obj{"gpu": true, "cuda_device": "1"}}, "", "1", "1"},
	{"list card", obj{"gpu": []any{1}, "vision": obj{"gpu": true, "cuda_device": 0}}, "vision.cuda_device", "1", "0"},
	// нумерация AMD (AC41)
	{"hip ordinal differs", obj{"backend": "hip", "gpu": 0, "hip_ordinal": 1, "vision": obj{"gpu": true, "cuda_device": 0}}, "vision.cuda_device", "1", "0"},
	{"hip ordinal matches", obj{"backend": "hip", "gpu": 0, "hip_ordinal": 1, "vision": obj{"gpu": true, "cuda_device": 1}}, "", "1", "1"},
	{"hip ordinal, encoder inherits", obj{"backend": "hip", "gpu": 0, "hip_ordinal": 1, "vision": obj{"gpu": true}}, "", "1", "1"},
	{"hip ordinal not a number", obj{"backend": "hip", "gpu": 0, "hip_ordinal": "x", "vision": obj{"gpu": true, "cuda_device": 0}}, "", "0", "0"},
	{"hip ordinal string", obj{"backend": "hip", "gpu": 0, "hip_ordinal": " 1 ", "vision": obj{"gpu": true, "cuda_device": 1}}, "", "1", "1"},
	{"hip ordinal empty", obj{"backend": "hip", "gpu": 0, "hip_ordinal": "", "vision": obj{"gpu": true, "cuda_device": 1}}, "vision.cuda_device", "0", "1"},
	{"hip without gpu and ordinal", obj{"backend": "hip", "vision": obj{"gpu": true, "cuda_device": 0}}, "gpu", "", "0"},
	{"hip ordinal without gpu", obj{"backend": "hip", "hip_ordinal": 2, "vision": obj{"gpu": true, "cuda_device": 2}}, "", "2", "2"},
	{"cuda backend named", obj{"backend": "cuda", "gpu": 0, "vision": obj{"gpu": true, "cuda_device": 0}}, "", "0", "0"},
}

// visionCases без раскладок, которые сервер не сверяет одной переменной (sycl), — только для kinds.
var visionOnlyCases = []cardCase{
	{"sycl backend, encoder own card", obj{"backend": "sycl", "gpu": 0, "vision": obj{"gpu": true, "cuda_device": 0}}, "backend", "", ""},
	{"sycl backend, encoder inherits", obj{"backend": "sycl", "gpu": 0, "vision": obj{"gpu": true}}, "", "", ""},
	{"encoder env hip var", obj{"gpu": 0, "vision": obj{"gpu": 1, "env": obj{"hip_visible_devices": "0"}}}, "vision.env.hip_visible_devices", "", ""},
}

func checkCard(t *testing.T, c cardCase) {
	t.Helper()
	rc := readRC(t, rcWith([]string{"--pack", "p"}, c.cfg))
	_, err := kinds.Derive(rc, input(nil, nil))
	ins, ierr := kinds.Inspect(rc, []string{"--max-context", "1024"}, nil)
	if ierr != nil {
		t.Fatal(ierr)
	}
	if c.wantKey == "" {
		if err != nil || len(ins.Warnings) != 0 {
			t.Fatalf("refused: %v %q", err, ins.Warnings)
		}
		return
	}
	refusal(t, err, c.wantKey, sprintf(visionText, c.wantKey))
	if !reflect.DeepEqual(ins.Warnings, []string{kinds.WarnTopologyUnsupported}) {
		t.Fatalf("warnings %q", ins.Warnings)
	}
}

// U9 §15.2: отказы топологии §6.3 (AC20, AC34).
func TestU9Topology(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		extra   obj
		model   []string
		wantKey string
	}{
		{"peer device in args", []string{"--pack", "p", "--peer-device", "1"}, nil, nil, "--peer-device"},
		{"expert cache device1 in user_args one element", []string{"--pack", "p"}, obj{"user_args": []string{"--expert-cache-device1=auto"}}, nil, "--expert-cache-device1"},
		{"layer split in args", []string{"--pack", "p", "--layer-split", "24"}, nil, nil, "--layer-split"},
		{"expert cache device2", []string{"--pack", "p", "--expert-cache-device2", "auto"}, nil, nil, "--expert-cache-device2"},
		{"expert cache device3", []string{"--pack", "p", "--expert-cache-device3", "auto"}, nil, nil, "--expert-cache-device3"},
		{"peer device joined in args", []string{"--pack", "p", "--peer-device=1"}, nil, nil, "--peer-device"},
		{"peer device in value place", []string{"--pack", "--peer-device=1"}, nil, nil, "--peer-device"},
		{"gpu list of two", []string{"--pack", "p"}, obj{"gpu": []any{0, 1}}, nil, "gpu"},
		{"gpu string of two", []string{"--pack", "p"}, obj{"gpu": "0,1"}, nil, "gpu"},
		{"gpu not a number", []string{"--pack", "p"}, obj{"gpu": "x"}, nil, "gpu"},
		{"gpu_roles", []string{"--pack", "p"}, obj{"gpu_roles": obj{"0": "main"}}, nil, "gpu_roles"},
		{"gpu_none", []string{"--pack", "p"}, obj{"gpu_none": true}, nil, "gpu_none"},
		{"split_serve", []string{"--pack", "p"}, obj{"split_serve": obj{"prefill_gpu": 0, "decode_gpu": 1}}, nil, "split_serve"},
		{"split_engine_note", []string{"--pack", "p"}, obj{"split_engine_note": "x"}, nil, "split_engine_note"},
		{"replicas 2", []string{"--pack", "p"}, obj{"replicas": 2}, nil, "replicas"},
		{"replicas not a number", []string{"--pack", "p"}, obj{"replicas": "2"}, nil, "replicas"},
		{"replicas true", []string{"--pack", "p"}, obj{"replicas": true}, nil, "replicas"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rc := readRC(t, rcWith(tc.args, tc.extra))
			_, err := kinds.Derive(rc, input(tc.model, nil))
			refusal(t, err, tc.wantKey, sprintf(topoText, tc.wantKey))
			ins, ierr := kinds.Inspect(rc, append([]string{"--max-context", "1024"}, tc.model...), nil)
			if ierr != nil {
				t.Fatal(ierr)
			}
			if !reflect.DeepEqual(ins.Warnings, []string{kinds.WarnTopologyUnsupported}) {
				t.Fatalf("warnings %q", ins.Warnings)
			}
		})
	}
	t.Run("multi-card flags in model or profile args", func(t *testing.T) {
		// п. 20 §5.5: флаги параллельности и многокарточного режима в args модели и профиля — ошибка разбора
		rc := readRC(t, rcWith([]string{"--pack", "p"}, nil))
		for _, f := range []string{"--peer-device", "--expert-cache-device1", "--expert-cache-device2", "--expert-cache-device3", "--layer-split",
			"--batch", "--slots", "--batch-groups", "--parallel"} {
			for _, in := range []kinds.Input{input([]string{f, "1"}, nil), input(nil, []string{f, "1"})} {
				_, err := kinds.Derive(rc, in)
				if err == nil || !strings.Contains(err.Error(), f+":") {
					t.Fatalf("%s: err %v", f, err)
				}
			}
			if _, err := kinds.Inspect(rc, []string{f, "1"}, nil); err == nil {
				t.Fatalf("Inspect accepted %s", f)
			}
		}
	})
	t.Run("env picks cards", func(t *testing.T) {
		for _, name := range []string{"CUDA_VISIBLE_DEVICES", "HIP_VISIBLE_DEVICES", "ROCR_VISIBLE_DEVICES", "ZE_AFFINITY_MASK",
			"ONEAPI_DEVICE_SELECTOR", "cuda_visible_devices"} {
			rc := readRC(t, rcWith([]string{"--pack", "p"}, obj{"gpu": 0, "env": obj{"GGML_X": "1", name: "0,1"}}))
			_, err := kinds.Derive(rc, input(nil, nil))
			refusal(t, err, "env."+name, sprintf(topoText, "env."+name))
		}
		if _, err := kinds.Derive(readRC(t, rcWith([]string{"--pack", "p"}, obj{"env": obj{"GGML_X": "1"}})), input(nil, nil)); err != nil {
			t.Fatalf("other env: %v", err)
		}
	})
	for _, c := range cardCases[:7] {
		t.Run("vision/"+c.name, func(t *testing.T) { checkCard(t, c) })
	}
}

// U9 §15.2: нумерация карт кодировщика картинок (AC41).
func TestU9VisionCards(t *testing.T) {
	for _, c := range append(append([]cardCase{}, cardCases...), visionOnlyCases...) {
		t.Run(c.name, func(t *testing.T) { checkCard(t, c) })
	}
}
