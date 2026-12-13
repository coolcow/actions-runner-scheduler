package central

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const web = `{"classes": [{"name": "web", "repo": "https://github.com/example-org/web", "labels": ["x"], "weight": 1, "runner": {"image": "i", "command": ["run"]}}]}`

func TestTheStoreKeepsCheckedConfigurationsAndTheirHistory(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	s.Now, s.Keep = func() time.Time { return now }, 3
	if _, err := s.Host("box"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty store: %v", err)
	}
	if _, err := s.Host("../etc"); err == nil {
		t.Fatal("a path as machine name")
	}
	if err := s.PutHost("box", []byte(`{"classes": []}`), "me"); err == nil {
		t.Fatal("a configuration without classes kept")
	}
	if err := s.PutHost("box", []byte(`{"name": "x", "classes": []}`), "me"); err == nil || !strings.Contains(err.Error(), "machine's own") {
		t.Fatalf("local keys: %v", err)
	}
	// A machine's own host.json is taken over without its local settings, once.
	own := `{"name": "box", "report": {"url": "https://o.example/api/report"}, "central": {}, "reserveCpus": 1,` + web[1:]
	if err := s.Adopt("box", []byte(own)); err != nil {
		t.Fatal(err)
	}
	if err := s.Adopt("box", []byte(own)); !errors.Is(err, ErrExists) {
		t.Fatalf("second offer: %v", err)
	}
	doc, _ := s.Host("box")
	if strings.Contains(string(doc), "report") || !strings.Contains(string(doc), "reserveCpus") {
		t.Fatalf("kept %s", doc)
	}
	_, _, v1, err := s.Effective("box")
	if err != nil || v1 == "" {
		t.Fatal(err)
	}
	for i := range 5 {
		now = now.Add(time.Minute)
		if err := s.PutHost("box", []byte(`{"reserveCpus": `+string(rune('2'+i))+`,`+web[1:]), "admin"); err != nil {
			t.Fatal(err)
		}
	}
	hist, err := s.History("box")
	if err != nil || len(hist) != 3 {
		t.Fatalf("history %d, %v", len(hist), err)
	}
	if !strings.Contains(string(hist[0].Doc), `"reserveCpus":5`) || hist[0].By != "admin" {
		t.Errorf("newest first: %s by %s", hist[0].Doc, hist[0].By)
	}
	_, _, v2, _ := s.Effective("box")
	if v2 == v1 {
		t.Error("version did not change")
	}

	// Shared classes are checked, and so is every machine with them.
	if err := s.PutClasses([]byte(`{"classes": [{"name": "Bad"}]}`), "admin"); err == nil {
		t.Fatal("invalid shared classes kept")
	}
	shared := `{"classes": [{"name": "api", "repo": "https://github.com/example-org/api", "labels": ["s"], "weight": 1, "runner": {"image": "i", "command": ["run"]}}]}`
	if err := s.PutClasses([]byte(shared), "admin"); err != nil {
		t.Fatal(err)
	}
	if err := s.PutHost("box", []byte(`{"catalog": {"classes": ["api"]},`+web[1:]), "admin"); err != nil {
		t.Fatal(err)
	}
	if err := s.PutClasses([]byte(`{"classes": []}`), "admin"); err == nil || !strings.Contains(err.Error(), "box would no longer work") {
		t.Fatalf("taking away a class a machine uses: %v", err)
	}
	if names, _ := s.Hosts(); len(names) != 1 || names[0] != "box" {
		t.Errorf("hosts %v", names)
	}
	if fi, err := os.Stat(filepath.Join(dir, "hosts", "box.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode: %v %v", fi, err)
	}
}
