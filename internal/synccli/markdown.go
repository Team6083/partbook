package synccli

// The report meant for a pull request comment. Every value in it comes from
// the pull request or the server, so each one is put in a code span, where
// neither Markdown, HTML nor mentions work.

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/syncrepo"
)

const (
	// maxMarkdown is the length of the file in characters, below the limits
	// of comments on the usual forges.
	maxMarkdown = 60000
	// reserved is kept free for the notes on what was left out.
	reserved      = 1000
	maxValue      = 200
	maxEntryLines = 40
)

// code puts s in a code span that s cannot end.
func code(s string) string {
	s = clean(s)
	if r := []rune(s); len(r) > maxValue {
		s = string(r[:maxValue]) + "…"
	}
	if s == "" {
		s = `""`
	}
	run, longest := 0, 0
	for _, c := range s {
		if c != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	fence := strings.Repeat("`", longest+1)
	if longest > 0 {
		s = " " + s + " "
	}
	return fence + s + fence
}

// section is one list of the report; entries are whole list items.
type section struct {
	title, noun string
	entries     []string
}

// markdown builds the file: head, which is always complete, then as many
// entries of the sections, in their order, as fit.
func markdown(head string, sections []section) string {
	budget := maxMarkdown - reserved - utf8.RuneCountInString(head)
	var body, notes strings.Builder
	for _, s := range sections {
		if len(s.entries) == 0 {
			continue
		}
		title := fmt.Sprintf("\n### %s (%d)\n\n", s.title, len(s.entries))
		budget -= utf8.RuneCountInString(title)
		body.WriteString(title)
		shown := 0
		for _, e := range s.entries {
			n := utf8.RuneCountInString(e)
			if n > budget {
				break
			}
			budget -= n
			body.WriteString(e)
			shown++
		}
		if left := len(s.entries) - shown; left > 0 {
			budget = 0 // nothing less important after a cut
			fmt.Fprintf(&notes, "> **Cut to fit: %d of %d %s are not shown.**\n", left, len(s.entries), s.noun)
		}
	}
	if notes.Len() > 0 {
		head += "\n" + notes.String() + "> Run the preview locally to see everything.\n"
	}
	return head + body.String()
}

// entry is a list item with sub-items.
func entry(first string, lines []string) string {
	if len(lines) > maxEntryLines {
		lines = append(lines[:maxEntryLines:maxEntryLines], fmt.Sprintf("and %d more", len(lines)-maxEntryLines))
	}
	s := "- " + first + "\n"
	for _, l := range lines {
		s += "  - " + l + "\n"
	}
	return s
}

func problemEntries(problems []syncrepo.Problem) []string {
	out := make([]string, len(problems))
	for i, p := range problems {
		s := code(p.Path)
		if p.Key != "" {
			s += " " + code(p.Key)
		}
		if p.Field != "" {
			s += " " + code(p.Field)
		}
		out[i] = "- " + s + ": " + code(p.Message) + "\n"
	}
	return out
}

const markdownTitle = "## partbook preview\n\n"

// checkMarkdown is the report when the files do not pass the offline check.
func checkMarkdown(source string, problems []syncrepo.Problem) string {
	head := markdownTitle + fmt.Sprintf("**The files of source %s have %d errors.** Nothing was compared with the server.\n",
		code(source), len(problems))
	return markdown(head, []section{{"Errors", "errors", problemEntries(problems)}})
}

func changeLines(changes []store.Change) []string {
	lines := make([]string, len(changes))
	for i, c := range changes {
		lines[i] = code(c.Field) + ": " + code(show(c.From)) + " → " + code(show(c.To))
	}
	return lines
}

// reportMarkdown is the report of a preview.
func reportMarkdown(rep *external.Report) string {
	s := rep.Summary
	head := markdownTitle + fmt.Sprintf("Source %s at version %d.\n\n", code(rep.Source), rep.BaseVersion) +
		fmt.Sprintf("**%d errors.** Create %d, adopt %d, update %d, activate %d, deactivate %d, delete %d, unchanged %d.\n",
			s.Errors, s.Create, s.Adopt, s.Update, s.Activate, s.Deactivate, s.Delete, s.Unchanged)
	if rep.Removals > 0 {
		head += fmt.Sprintf("\n> **This removes %d records** (maximum %d).\n", rep.Removals, rep.MaxRemovals)
	}
	if rep.Removals > rep.MaxRemovals {
		head += "> **More than the maximum: an apply would be refused.**\n"
	}
	if s.Adopt > 0 {
		head += fmt.Sprintf("\n> **This takes over %d objects of partbook for good.**\n", s.Adopt)
	}
	if s.Errors == 0 && s.Create+s.Adopt+s.Update+s.Activate+rep.Removals == 0 {
		head += "\nNo changes.\n"
	}
	removals := section{title: "Removals", noun: "removals"}
	changes := section{title: "Changes", noun: "changed records"}
	creates := section{title: "New records", noun: "new records"}
	// Those that change content come first, so that a cut keeps them.
	var adopts, plainAdopts []string
	for _, it := range rep.Items {
		name := fmt.Sprintf("%s %s in %s", kindLabel(it.Kind), code(it.Key), code(it.Path))
		switch {
		case removes(it.Action):
			verb := "Delete"
			if it.Action == store.ActionDeactivate {
				verb = "Deactivate"
			}
			removals.entries = append(removals.entries, "- **"+verb+"** "+name+"\n")
		case len(it.Errors) > 0:
		case it.Action == store.ActionCreate:
			creates.entries = append(creates.entries, "- "+name+"\n")
		case it.Action == external.ActionAdopt && len(it.Changes) == 0:
			plainAdopts = append(plainAdopts, "- "+name+"\n")
		case it.Action == external.ActionAdopt:
			adopts = append(adopts, entry(name, changeLines(it.Changes)))
		default:
			if it.Action == store.ActionActivate {
				name = "**Activate** " + name
			}
			changes.entries = append(changes.entries, entry(name, changeLines(it.Changes)))
		}
	}
	errs := section{"Errors", "errors", problemEntries(itemProblems(rep.Items))}
	adoptions := section{"Taken over", "records taken over", append(adopts, plainAdopts...)}
	return markdown(head, []section{removals, errs, adoptions, changes, creates})
}
