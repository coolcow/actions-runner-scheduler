package migrate

import (
	"reflect"
	"testing"
)

func rules(t *testing.T, specs ...string) []Rule {
	t.Helper()
	var out []Rule
	for _, s := range specs {
		r, err := ParseRule(s)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestParseRule(t *testing.T) {
	r, err := ParseRule(" ubuntu-latest = self-hosted, linux ,check")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r, Rule{From: []string{"ubuntu-latest"}, To: []string{"self-hosted", "linux", "check"}}) {
		t.Fatalf("got %+v", r)
	}
	for _, bad := range []string{"", "ubuntu-latest", "=check", "ubuntu-latest=", "a=[b]", "a=${{ x }}"} {
		if _, err := ParseRule(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestRewrite(t *testing.T) {
	r := rules(t, "ubuntu-latest=self-hosted,linux,check", "self-hosted,linux=self-hosted,linux,heavy")
	cases := []struct {
		name, in, want string
	}{
		{"scalar", "jobs:\n  a:\n    runs-on: ubuntu-latest\n    steps: []\n",
			"jobs:\n  a:\n    runs-on: [self-hosted, linux, check]\n    steps: []\n"},
		{"quoted with comment", "    runs-on: 'Ubuntu-Latest'  # fast\n",
			"    runs-on: [self-hosted, linux, check] # fast\n"},
		{"flow list in another order", "    runs-on: [linux, \"self-hosted\"]\n",
			"    runs-on: [self-hosted, linux, heavy]\n"},
		{"block list", "    runs-on:\n      - self-hosted\n      # why\n      - linux\n    steps: []\n",
			"    runs-on: [self-hosted, linux, heavy]\n    steps: []\n"},
		{"block list at the key's indent", "    runs-on:\n    - self-hosted\n    - linux\n    steps: []\n",
			"    runs-on: [self-hosted, linux, heavy]\n    steps: []\n"},
		{"no rule", "    runs-on: macos-latest\n", "    runs-on: macos-latest\n"},
		{"subset is no match", "    runs-on: [self-hosted]\n", "    runs-on: [self-hosted]\n"},
		{"expression", "    runs-on: ${{ matrix.os }}\n", "    runs-on: ${{ matrix.os }}\n"},
		{"group", "    runs-on:\n      group: big\n      labels: ubuntu-latest\n",
			"    runs-on:\n      group: big\n      labels: ubuntu-latest\n"},
		{"crlf and last line", "a:\r\n  runs-on: ubuntu-latest", "a:\r\n  runs-on: [self-hosted, linux, check]"},
		{"crlf", "  runs-on: ubuntu-latest\r\nx: 1\r\n", "  runs-on: [self-hosted, linux, check]\r\nx: 1\r\n"},
		{"to one label", "  runs-on: [self-hosted, linux]\n", "  runs-on: [self-hosted, linux, heavy]\n"},
		{"hash in quotes", "  runs-on: \"a#b\"\n", "  runs-on: \"a#b\"\n"},
	}
	for _, c := range cases {
		got, _ := Rewrite(c.in, r)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestRewriteReportsUses(t *testing.T) {
	src := "jobs:\n  a:\n    runs-on: ubuntu-latest\n  b:\n    runs-on: ${{ matrix.os }}\n  c:\n    runs-on:\n      - x\n      - y\n"
	out, uses := Rewrite(src, rules(t, "ubuntu-latest=check"))
	want := []Use{
		{Line: 3, Labels: []string{"ubuntu-latest"}, To: []string{"check"}},
		{Line: 5, Skip: "expression"},
		{Line: 7, Labels: []string{"x", "y"}},
	}
	if !reflect.DeepEqual(uses, want) {
		t.Fatalf("got %+v\nwant %+v", uses, want)
	}
	if out != "jobs:\n  a:\n    runs-on: check\n  b:\n    runs-on: ${{ matrix.os }}\n  c:\n    runs-on:\n      - x\n      - y\n" {
		t.Fatalf("out %q", out)
	}
	// Without rules, nothing changes.
	if out, _ := Rewrite(src, nil); out != src {
		t.Fatalf("changed without rules: %q", out)
	}
}

func TestRepoAPI(t *testing.T) {
	for in, want := range map[string]string{
		"example-org/app":                          "https://api.github.com/repos/example-org/app",
		"https://github.com/example-org/app.git":   "https://api.github.com/repos/example-org/app",
		"https://ghe.example.com/example-org/app/": "https://ghe.example.com/api/v3/repos/example-org/app",
	} {
		got, err := RepoAPI(in)
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v", in, got, err)
		}
	}
	if _, err := RepoAPI("example-org"); err == nil {
		t.Error("want an error for a bare owner")
	}
}
