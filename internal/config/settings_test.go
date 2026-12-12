package config

import "testing"

// Q7: Settings — глобальные настройки без каталога: моделей, документа, списков и предупреждений каталога нет.
func TestSettingsHasNoCatalog(t *testing.T) {
	c := &Config{Path: "p", Version: "v", Swap: Swap{DefaultModel: "a"}, Models: []Model{{ID: "a",
		Variants: []Variant{{Name: "ru", Bias: []byte("[[1,2]]")}}}}, ModelsDoc: &ModelsDoc{},
		ModelWarnings: map[string][]string{"a": {"w"}}, BiasLists: []BiasList{{File: "f"}}, Runtimes: []Runtime{{ID: "l"}}}
	s := c.Settings()
	if s == c || s.Path != "p" || s.Version != "v" || s.Swap.DefaultModel != "a" {
		t.Fatalf("settings %+v", s)
	}
	if s.Models != nil || s.ModelsDoc != nil || s.ModelWarnings != nil || s.BiasLists != nil || s.Runtimes != nil {
		t.Fatalf("settings keep the catalog: %+v", s)
	}
	if len(c.Models) != 1 || c.Models[0].Variants == nil {
		t.Fatal("the source config changed")
	}
}
