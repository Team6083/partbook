package synccli

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/store"
)

var backticks = regexp.MustCompile("`+")

// outsideCode is line without its code spans: a span ends at the next run of
// backticks as long as the one that opened it.
func outsideCode(line string) string {
	var out strings.Builder
	for {
		open := backticks.FindStringIndex(line)
		if open == nil {
			return out.String() + line
		}
		out.WriteString(line[:open[0]])
		n := open[1] - open[0]
		rest := line[open[1]:]
		end := -1
		for _, m := range backticks.FindAllStringIndex(rest, -1) {
			if m[1]-m[0] == n {
				end = m[1]
				break
			}
		}
		if end < 0 {
			return out.String() + line[open[0]:]
		}
		line = rest[end:]
	}
}

func TestMarkdownCannotBeInjected(t *testing.T) {
	const evil = "x` @everyone <img src=x> | [l](http://e) `` ``` \n# head\r\n</details>\u2028@team/all"
	rep := &external.Report{Source: "s", BaseVersion: 1, Removals: 1, MaxRemovals: 0, Summary: external.Summary{Errors: 1},
		Items: []external.Item{
			{Kind: imports.KindParts, Key: evil, Path: evil, Action: store.ActionDelete},
			{Kind: imports.KindParts, Key: evil, Path: evil, Action: store.ActionUpdate,
				Changes: []store.Change{{Field: evil, From: evil, To: []any{evil}}, {Field: "`", From: nil, To: ""}}},
			{Kind: imports.KindParts, Key: evil, Path: evil, Action: store.ActionCreate},
			{Kind: imports.KindParts, Key: evil, Path: evil, Action: external.ActionAdopt},
			{Kind: imports.KindParts, Key: evil, Path: evil, Action: external.ActionAdopt,
				Changes: []store.Change{{Field: evil, From: evil, To: evil}}},
			{Kind: imports.KindParts, Key: evil, Path: evil, Action: store.ActionUpdate,
				Errors: []imports.ItemError{{Code: evil, Field: evil, Message: evil}}},
		}}
	md := reportMarkdown(rep)
	for _, line := range strings.Split(md, "\n") {
		text := outsideCode(line)
		for _, bad := range []string{"@", "<", "|", "](", "`", "everyone"} {
			if strings.Contains(text, bad) {
				t.Errorf("%q outside a code span in %q", bad, line)
			}
		}
		if strings.HasPrefix(line, "# head") {
			t.Errorf("a heading from a value: %q", line)
		}
	}
}

func TestMarkdownIsCutToFit(t *testing.T) {
	rep := &external.Report{Source: "s", BaseVersion: 4, MaxRemovals: 20, Summary: external.Summary{Errors: 3}}
	add := func(n int, action string) {
		for i := range n {
			it := external.Item{Kind: imports.KindParts, Key: fmt.Sprintf("%s-%d", action, i),
				Path: "parts/" + strings.Repeat("零", 40), Action: action}
			if action == store.ActionUpdate {
				for j := range 100 {
					it.Changes = append(it.Changes, store.Change{Field: fmt.Sprint("f", j), From: strings.Repeat("a", 500), To: "b"})
				}
			}
			rep.Items = append(rep.Items, it)
		}
	}
	add(2000, store.ActionDeactivate)
	add(5, store.ActionUpdate)
	add(5, store.ActionCreate)
	rep.Items = append(rep.Items, external.Item{Kind: imports.KindParts, Key: "broken", Action: store.ActionUpdate,
		Errors: []imports.ItemError{{Message: "no"}}})
	rep.Summary.Deactivate, rep.Removals = 2000, 2000
	md := reportMarkdown(rep)
	if n := utf8.RuneCountInString(md); n > maxMarkdown {
		t.Errorf("%d characters", n)
	}
	head, _, _ := strings.Cut(md, "### ")
	for _, want := range []string{"**3 errors.**", "deactivate 2000,", "removes 2000 records", "of 2000 removals are not shown",
		"of 5 changed records are not shown", "of 5 new records are not shown"} {
		if !strings.Contains(head, want) {
			t.Errorf("no %q before the lists:\n%s", want, head)
		}
	}

	// A record with very many changes is shortened, not dropped.
	rep.Items = rep.Items[2000:2001]
	if md := reportMarkdown(rep); !strings.Contains(md, "and 60 more") {
		t.Errorf("not shortened:\n%.2000s", md)
	}
}
