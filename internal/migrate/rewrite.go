// Package migrate moves the jobs of a repository's workflows to the labels of an ARSch class: it
// finds every `runs-on` in .github/workflows, rewrites the ones a rule names, and can open a pull
// request with the change. The rewrite works on lines, so everything else in a workflow (order,
// comments, quoting) stays as it was.
package migrate

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// A Rule moves the jobs that ask for exactly the labels From (in any order, case ignored, as
// GitHub matches them) to the labels To.
type Rule struct {
	From []string
	To   []string
}

// ParseRule reads "from=to", each side a comma-separated list of labels, such as
// "ubuntu-latest=self-hosted,linux,check".
func ParseRule(s string) (Rule, error) {
	from, to, ok := strings.Cut(s, "=")
	r := Rule{From: splitLabels(from), To: splitLabels(to)}
	if !ok || len(r.From) == 0 || len(r.To) == 0 {
		return Rule{}, fmt.Errorf("rule %q: want from=to, such as ubuntu-latest=self-hosted,linux,check", s)
	}
	for _, l := range append(append([]string{}, r.From...), r.To...) {
		if strings.ContainsAny(l, "[]{}#:'\"$ ") {
			return Rule{}, fmt.Errorf("rule %q: %q is no plain label", s, l)
		}
	}
	return r, nil
}

func splitLabels(s string) []string {
	var out []string
	for _, l := range strings.Split(s, ",") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// A Use is one `runs-on` in a workflow.
type Use struct {
	Line   int      // 1-based line of the runs-on key
	Labels []string // what the job asks for; nil when Skip is set
	To     []string // the labels it gets; nil when no rule matched
	Skip   string   // why it cannot be read (an expression, a runner group); empty otherwise
}

var runsOnKey = regexp.MustCompile(`^(\s*)runs-on:(.*)$`)

// Rewrite returns src with every `runs-on` a rule matches rewritten to the rule's labels, and every
// `runs-on` it found.
func Rewrite(src string, rules []Rule) (string, []Use) {
	lines := strings.SplitAfter(src, "\n")
	var out strings.Builder
	var uses []Use
	for i := 0; i < len(lines); i++ {
		m := runsOnKey.FindStringSubmatch(strings.TrimRight(lines[i], "\r\n"))
		if m == nil {
			out.WriteString(lines[i])
			continue
		}
		indent := m[1]
		value, comment := splitComment(m[2])
		use := Use{Line: i + 1}
		end := i // last line of this runs-on
		switch {
		case value == "":
			// A block below the key: a list of labels, or a mapping (group, labels).
			var items []string
			for j := i + 1; j < len(lines); j++ {
				t := strings.TrimRight(lines[j], "\r\n")
				s := strings.TrimSpace(t)
				if s == "" || strings.HasPrefix(s, "#") {
					continue
				}
				ind := len(t) - len(strings.TrimLeft(t, " \t"))
				if strings.HasPrefix(s, "- ") || s == "-" {
					if ind < len(indent) {
						break
					}
					item, _ := splitComment(strings.TrimPrefix(s, "-"))
					items = append(items, item)
					end = j
					continue
				}
				if ind > len(indent) {
					use.Skip = "runner group or multi-line form"
				}
				break
			}
			if use.Skip == "" {
				if len(items) == 0 {
					use.Skip = "no labels"
				} else {
					use.Labels, use.Skip = labels(items)
				}
			}
		case strings.HasPrefix(value, "["):
			if !strings.HasSuffix(value, "]") {
				use.Skip = "multi-line list"
				break
			}
			use.Labels, use.Skip = labels(strings.Split(value[1:len(value)-1], ","))
		case strings.HasPrefix(value, "{"):
			use.Skip = "runner group"
		default:
			use.Labels, use.Skip = labels([]string{value})
		}
		if use.Skip != "" {
			use.Labels = nil
		} else if r, ok := match(rules, use.Labels); ok {
			use.To = r.To
		}
		uses = append(uses, use)
		if use.To == nil {
			for k := i; k <= end; k++ {
				out.WriteString(lines[k])
			}
		} else {
			nl := lineEnd(lines[end])
			line := indent + "runs-on: " + format(use.To)
			if comment != "" {
				line += " " + comment
			}
			out.WriteString(line + nl)
		}
		i = end
	}
	return out.String(), uses
}

// splitComment cuts a trailing " # comment" outside quotes off a YAML value.
func splitComment(v string) (value, comment string) {
	quote := byte(0)
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || v[i-1] == ' ' || v[i-1] == '\t'):
			return strings.TrimSpace(v[:i]), strings.TrimSpace(v[i:])
		}
	}
	return strings.TrimSpace(v), ""
}

// labels unquotes the items of a runs-on; an expression cannot be rewritten.
func labels(items []string) ([]string, string) {
	var out []string
	for _, it := range items {
		it = strings.TrimSpace(it)
		if strings.Contains(it, "${{") {
			return nil, "expression"
		}
		if len(it) >= 2 && (it[0] == '\'' || it[0] == '"') && it[len(it)-1] == it[0] {
			it = it[1 : len(it)-1]
		}
		if it != "" {
			out = append(out, it)
		}
	}
	if len(out) == 0 {
		return nil, "no labels"
	}
	return out, ""
}

func match(rules []Rule, labels []string) (Rule, bool) {
	key := setKey(labels)
	for _, r := range rules {
		if setKey(r.From) == key {
			return r, true
		}
	}
	return Rule{}, false
}

func setKey(labels []string) string {
	s := make([]string, len(labels))
	for i, l := range labels {
		s[i] = strings.ToLower(l)
	}
	sort.Strings(s)
	return strings.Join(compact(s), "\x00")
}

func compact(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

func format(labels []string) string {
	if len(labels) == 1 {
		return labels[0]
	}
	return "[" + strings.Join(labels, ", ") + "]"
}

func lineEnd(line string) string {
	switch {
	case strings.HasSuffix(line, "\r\n"):
		return "\r\n"
	case strings.HasSuffix(line, "\n"):
		return "\n"
	}
	return ""
}

// Describe writes labels as a workflow would.
func Describe(labels []string) string { return format(labels) }
