package config

import (
	"strings"
	"testing"
)

func TestImageCacheNeedsALimitAndGetsDefaults(t *testing.T) {
	h, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"imageCache":{"maxGB":30}`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	a := h.ImageCache
	if a.MaxBytes() != 30e9 || a.MinFreeBytes() != 5e9 || a.MaxAgeDays != 14 || a.Dir != DefaultImageCacheDir {
		t.Fatalf("defaults: %+v", a)
	}
	for _, bad := range []string{`{}`, `{"maxGB":-1}`, `{"maxGB":1,"maxAgeDays":-1}`, `{"maxGB":1,"minFreeGB":-2}`, `{"maxGB":1,"dir":"cache"}`, `{"maxGB":1,"dir":"/"}`} {
		if _, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"imageCache":`+bad, 1))); err == nil || !strings.Contains(err.Error(), "imageCache") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// Both caches in one directory would sweep each other's files.
	same := `"reserveCpus":2,"actionsCache":{"maxGB":1,"dir":"/c"},"imageCache":{"maxGB":1,"dir":"/c/"}`
	if _, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, same, 1))); err == nil || !strings.Contains(err.Error(), "imageCache.dir") {
		t.Errorf("same dir: %v", err)
	}
}

func TestTheImageCacheBelongsToTheNode(t *testing.T) {
	local, err := Parse([]byte(`{"name": "box", "report": {"url": "https://o.example/api/report"}, "central": {}, "imageCache": {"maxGB": 10}}`))
	if err != nil {
		t.Fatal(err)
	}
	h, err := local.FromOverview([]byte(centralDoc), []byte(sharedClasses))
	if err != nil {
		t.Fatal(err)
	}
	if h.ImageCache == nil || h.ImageCache.MaxGB != 10 {
		t.Fatalf("the node keeps its image cache: %+v", h.ImageCache)
	}
	if _, err := local.FromOverview([]byte(`{"imageCache": {"maxGB": 900}, "classes": []}`), nil); err == nil || !strings.Contains(err.Error(), "machine") {
		t.Fatalf("imageCache from the overview: %v", err)
	}
}
