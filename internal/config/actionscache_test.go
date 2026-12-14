package config

import (
	"strings"
	"testing"
)

func TestActionsCacheNeedsALimitAndGetsDefaults(t *testing.T) {
	h, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"actionsCache":{"maxGB":20}`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	a := h.ActionsCache
	if a.MaxBytes() != 20e9 || a.MinFreeBytes() != 5e9 || a.MaxAgeDays != 14 || a.Dir != DefaultCacheDir {
		t.Fatalf("defaults: %+v", a)
	}
	for _, bad := range []string{`{}`, `{"maxGB":-1}`, `{"maxGB":1,"maxAgeDays":-1}`, `{"maxGB":1,"minFreeGB":-2}`, `{"maxGB":1,"dir":"cache"}`, `{"maxGB":1,"dir":"/"}`} {
		if _, err := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"actionsCache":`+bad, 1))); err == nil || !strings.Contains(err.Error(), "actionsCache") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	zero, _ := Parse([]byte(strings.Replace(valid, `"reserveCpus":2`, `"reserveCpus":2,"actionsCache":{"maxGB":1,"minFreeGB":0}`, 1)))
	if zero == nil || zero.ActionsCache.MinFreeBytes() != 0 {
		t.Errorf("minFreeGB 0 must stay 0")
	}
}

func TestTheActionsCacheBelongsToTheNode(t *testing.T) {
	local, err := Parse([]byte(`{"name": "box", "report": {"url": "https://o.example/api/report"}, "central": {}, "actionsCache": {"maxGB": 10}}`))
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.Replace(centralDoc, `"labels": ["x"],`, `"labels": ["x"], "actionsCache": true,`, 1)
	h, err := local.FromOverview([]byte(doc), []byte(sharedClasses))
	if err != nil {
		t.Fatal(err)
	}
	if h.ActionsCache == nil || h.ActionsCache.MaxGB != 10 || !h.UsesActionsCache(h.Classes[0]) || h.UsesActionsCache(h.Classes[1]) {
		t.Fatalf("the node keeps its cache, the class asks for it: %+v %+v", h.ActionsCache, h.Classes[0])
	}
	// The coordinator cannot turn the cache on, move it or resize it.
	if _, err := local.FromOverview([]byte(`{"actionsCache": {"maxGB": 900}, "classes": []}`), nil); err == nil || !strings.Contains(err.Error(), "machine") {
		t.Fatalf("actionsCache from the overview: %v", err)
	}
	// Without the node's cache a class that asks for it uses GitHub's.
	local.ActionsCache = nil
	h, _ = local.FromOverview([]byte(doc), []byte(sharedClasses))
	if h.UsesActionsCache(h.Classes[0]) {
		t.Fatal("no cache on the node")
	}
}
