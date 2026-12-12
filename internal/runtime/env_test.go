//go:build windows

package runtime

import (
	"reflect"
	"testing"
)

// Окружение процесса llama-server (перенесено из TestChildEnvFiltersLlamaSettings супервизора): LLAMA_API_KEY и
// LLAMA_ARG_* удаляются без учёта регистра, остальные записи сохраняются в прежнем порядке.
func TestFilterLlamaEnvFiltersLlamaSettings(t *testing.T) {
	env := []string{
		"PATH=C:\\tools", "LLAMA_API_KEY=private-key", "llama_api_key=lower-key", "LlAmA_ApI_KeY=mixed-key",
		"LLAMA_ARG_HOST=0.0.0.0", "llama_arg_port=9000", "LlAmA_ArG_API_KEY=another-key", "LLAMA_ARG_=value",
		"TEMP=C:\\temp", "LLAMA_API_KEY_FILE=keep", "LLAMA_ARG=keep", "LLAMA_ARGX=keep", "MY_LLAMA_ARG_MODEL=keep=all",
	}
	want := []string{
		"PATH=C:\\tools", "TEMP=C:\\temp", "LLAMA_API_KEY_FILE=keep", "LLAMA_ARG=keep", "LLAMA_ARGX=keep", "MY_LLAMA_ARG_MODEL=keep=all",
	}
	if !reflect.DeepEqual(FilterLlamaEnv(env), want) {
		t.Fatal("child environment must remove llama overrides case-insensitively and preserve other entries")
	}
}
