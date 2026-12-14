package main

import (
	"flag"
	"testing"
)

func TestMapFlagRepeats(t *testing.T) {
	var m mapFlag
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.Var(&m, "map", "")
	if err := fs.Parse([]string{"-map", "ubuntu-latest=check", "-map", "self-hosted,linux=heavy"}); err != nil {
		t.Fatal(err)
	}
	if len(m) != 2 || m[1].From[1] != "linux" || m[1].To[0] != "heavy" {
		t.Fatalf("got %+v", m)
	}
	if err := fs.Parse([]string{"-map", "nothing"}); err == nil {
		t.Fatal("want an error")
	}
}
