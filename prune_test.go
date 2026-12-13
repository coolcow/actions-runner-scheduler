package main

import (
	"reflect"
	"testing"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
)

func TestStaleScaleSetsAreOnlyThisHostsUnknownOnes(t *testing.T) {
	host, err := config.Parse([]byte(`{"name":"main","classes":[
 {"name":"scheduler-ci","repo":"https://github.com/o/a","labels":["x"],"weight":1,"runner":{"image":"i","command":["/run.sh"]}},
 {"name":"check","repo":"https://github.com/o/a","labels":["y"],"weight":1,"runner":{"image":"i","command":["/run.sh"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := staleScaleSets(host, []string{"scheduler-ci-main", "check-main", "lint-main", "lint-build-2", "old-main", "main"})
	if want := []string{"lint-main", "old-main"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stale = %v, want %v", got, want)
	}
}

func TestScaleSetOfACoordinatedClassIsStale(t *testing.T) {
	host, err := config.Parse([]byte(`{"name":"main","coordinated":true,"report":{"url":"https://o.example/api/report"},"classes":[
 {"name":"check","repo":"https://github.com/o/a","labels":["y"],"weight":1,"runner":{"image":"i","command":["/run.sh"]}},
 {"name":"x-main","repo":"https://github.com/o/a","labels":["z"],"weight":1,"runner":{"image":"i","command":["/run.sh"]}},
 {"name":"own","coordinated":false,"repo":"https://github.com/o/a","labels":["w"],"weight":1,"runner":{"image":"i","command":["/run.sh"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := staleScaleSets(host, []string{"check-main", "check", "x-main", "x-main-main", "own-main"})
	if want := []string{"check-main", "x-main-main"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stale = %v, want %v", got, want)
	}
}
