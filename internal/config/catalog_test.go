package config

import (
	"os"
	"strings"
	"testing"
)

const catalogFile = `{"classes":[
 {"name":"web-check","repo":"https://github.com/o/web","labels":["check"],"weight":1,"runner":{"image":"i","command":["/r"]}},
 {"name":"docs","repo":"https://github.com/o/docs","labels":["docs"],"weight":1,"memoryMB":512,"runner":{"image":"i","command":["/r"]}}]}`

func TestCatalogAddsSharedClasses(t *testing.T) {
	h, err := Parse([]byte(`{"name":"laptop","catalog":{"repo":"o/config","classes":["docs"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c := h.Catalog; c.Branch != "priority" || c.Path != "classes.json" || c.TokenEnv != "GITHUB_RUNNER_ACCESS_TOKEN" || c.IntervalSeconds != 60 {
		t.Fatalf("defaults %+v", c)
	}
	full, err := h.WithCatalog([]byte(catalogFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Classes) != 1 || full.Classes[0].Name != "docs" || full.Classes[0].MemoryMB != 512 || len(h.Classes) != 0 {
		t.Fatalf("classes %+v (host %+v)", full.Classes, h.Classes)
	}
}

func TestCatalogAllClassesBesideOwnOnes(t *testing.T) {
	h, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"catalog":{"repo":"o/config"}`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	full, err := h.WithCatalog([]byte(catalogFile))
	if err != nil || len(full.Classes) != 3 || full.Classes[1].MemoryMB != 1024 {
		t.Fatalf("%v %+v", err, full)
	}
}

func TestCatalogProblemsAreNamed(t *testing.T) {
	h, _ := Parse([]byte(`{"name":"x","catalog":{"repo":"o/config","classes":["gone"]}}`))
	for name, raw := range map[string]string{
		"missing class": catalogFile,
		"empty file":    "",
		"unknown field": `{"classes":[],"extra":1}`,
	} {
		if _, err := h.WithCatalog([]byte(raw)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	dup, _ := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"catalog":{"repo":"o/config"}`, 1)))
	clash := strings.Replace(catalogFile, `"web-check"`, `"check"`, 1)
	if _, err := dup.WithCatalog([]byte(clash)); err == nil {
		t.Error("class in host.json and catalog accepted")
	}
	bad := strings.Replace(catalogFile, `"weight":1,"memoryMB"`, `"weight":0,"memoryMB"`, 1)
	h2, _ := Parse([]byte(`{"name":"x","catalog":{"repo":"o/config"}}`))
	if _, err := h2.WithCatalog([]byte(bad)); err == nil {
		t.Error("invalid catalog class accepted")
	}
	if _, err := Parse([]byte(`{"name":"x","catalog":{"repo":"nope"}}`)); err == nil {
		t.Error("bad catalog repo accepted")
	}
	if _, err := Parse([]byte(`{"name":"x"}`)); err == nil {
		t.Error("host without classes and catalog accepted")
	}
}

func TestExampleCatalogIsValid(t *testing.T) {
	raw, err := os.ReadFile("../../examples/classes.json")
	if err != nil {
		t.Fatal(err)
	}
	h, _ := Parse([]byte(`{"name":"x","catalog":{"repo":"o/config"}}`))
	if full, err := h.WithCatalog(raw); err != nil || len(full.Classes) == 0 {
		t.Fatalf("examples/classes.json: %v", err)
	}
}

// The catalog decides what runs on a host; the override branch is meant to be written by many.
func TestCatalogOnTheBranchOfTheOverridesIsNoticed(t *testing.T) {
	for config, want := range map[string]bool{
		`"catalog":{"repo":"o/config"},"overrides":{"repo":"o/config"}`:                           true, // both default to the branch priority
		`"catalog":{"repo":"O/Config"},"overrides":{"repo":"o/config"}`:                           true,
		`"catalog":{"repo":"o/config","branch":"main"},"overrides":{"repo":"o/config"}`:           false,
		`"catalog":{"repo":"o/classes"},"overrides":{"repo":"o/config"}`:                          false,
		`"catalog":{"repo":"o/config"}`:                                                           false,
		`"overrides":{"repo":"o/config"}`:                                                         false,
		`"catalog":{"repo":"o/config","branch":"x"},"overrides":{"repo":"o/config","branch":"x"}`: true,
	} {
		raw := strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,`+config, 1)
		h, err := Parse([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", config, err)
		}
		if got := h.CatalogSharesOverrides(); got != want {
			t.Errorf("%s: shares = %v, want %v", config, got, want)
		}
	}
}
