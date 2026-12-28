package parts

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/team6083/partbook/internal/domain"
)

// Limits of links.
const (
	MaxLinks        = 20
	MaxLinkURLLen   = 2048
	MaxLinkTitleLen = 200
)

// LinkKindOther is the kind that says nothing by itself, so it needs a title.
const LinkKindOther = "other"

var linkKinds = []string{"cad", "drawing", "datasheet", "guide", LinkKindOther}

// Link is a resource related to a part, stored elsewhere: partbook keeps the
// address only and never fetches it.
type Link struct {
	Kind  string  `bson:"kind" json:"kind"`
	URL   string  `bson:"url" json:"url"`
	Title *string `bson:"title" json:"title"` // nil when not given
}

// EffectiveLink is one entry of the links to show for a part.
type EffectiveLink struct {
	Link
	// Source is "own" or "template" (inherited from its template part).
	Source string `json:"source"`
}

// checkLinks validates the links of an input.
func checkLinks(f *domain.FieldErrors, list []Link) {
	if len(list) > MaxLinks {
		f.Add("links", domain.FieldTooLong, fmt.Sprintf("must have at most %d entries", MaxLinks))
		return
	}
	for i, l := range list {
		field := fmt.Sprintf("links[%d]", i)
		switch {
		case l.Kind == "":
			f.Add(field+".kind", domain.FieldRequired, "the kind is required")
		case !slices.Contains(linkKinds, l.Kind):
			f.Add(field+".kind", domain.FieldInvalid, "must be one of "+strings.Join(linkKinds, ", "))
		}
		if l.URL == "" {
			f.Add(field+".url", domain.FieldRequired, "the URL is required")
		} else {
			domain.WebURL(f, field+".url", l.URL, MaxLinkURLLen)
		}
		switch {
		case l.Title != nil && *l.Title == "":
			f.Add(field+".title", domain.FieldRequired, "must not be empty; use null for no title")
		case l.Title != nil && utf8.RuneCountInString(*l.Title) > MaxLinkTitleLen:
			f.Add(field+".title", domain.FieldTooLong, fmt.Sprintf("must be at most %d characters", MaxLinkTitleLen))
		case l.Kind == LinkKindOther && (l.Title == nil || strings.TrimSpace(*l.Title) == ""):
			f.Add(field+".title", domain.FieldRequired, "a link of kind other needs a title")
		}
	}
}

// copyLinks returns a list of its own that is never nil.
func copyLinks(list []Link) []Link {
	return append([]Link{}, list...)
}

// effectiveLinks are the links to show for p. Unlike images, they add up: a
// variant has those of its template part, then its own, duplicates included.
func effectiveLinks(p *Part, env *Env) []EffectiveLink {
	out := []EffectiveLink{}
	add := func(list []Link, source string) {
		for _, l := range list {
			out = append(out, EffectiveLink{Link: l, Source: source})
		}
	}
	if p.VariantOfID != nil {
		add(env.TemplateLinks[*p.VariantOfID], SourceTemplate)
	}
	add(p.Links, SourceOwn)
	return out
}
