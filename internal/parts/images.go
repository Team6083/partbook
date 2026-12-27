package parts

import (
	"fmt"
	"unicode/utf8"

	"github.com/team6083/partbook/internal/domain"
)

// Limits of images. The field is a list so that MaxImages can grow; the first
// image is the main one.
const (
	MaxImages      = 1
	MaxImageURLLen = 2048
	MaxImageAltLen = 200
)

// Image is a picture of a part, stored elsewhere: partbook keeps the address
// only and never fetches it.
type Image struct {
	URL string  `bson:"url" json:"url"`
	Alt *string `bson:"alt" json:"alt"` // nil when not given
}

// EffectiveImage is one entry of the images to show for a part.
type EffectiveImage struct {
	Image
	// Source is "own" or "template" (inherited from its template part).
	Source string `json:"source"`
}

// checkImages validates the images of an input.
func checkImages(f *domain.FieldErrors, list []Image) {
	if len(list) > MaxImages {
		f.Add("images", domain.FieldTooLong, fmt.Sprintf("must have at most %d entries", MaxImages))
		return
	}
	for i, im := range list {
		field := fmt.Sprintf("images[%d]", i)
		if im.URL == "" {
			f.Add(field+".url", domain.FieldRequired, "the URL is required")
		} else {
			domain.HTTPSURL(f, field+".url", im.URL, MaxImageURLLen)
		}
		if im.Alt == nil {
			continue
		}
		if *im.Alt == "" {
			f.Add(field+".alt", domain.FieldRequired, "must not be empty; use null for no text")
		} else if utf8.RuneCountInString(*im.Alt) > MaxImageAltLen {
			f.Add(field+".alt", domain.FieldTooLong, fmt.Sprintf("must be at most %d characters", MaxImageAltLen))
		}
	}
}

// copyImages returns a list of its own that is never nil.
func copyImages(list []Image) []Image {
	return append([]Image{}, list...)
}

// effectiveImages are the images to show for p: its own, or when it has none
// and is a variant, those of its template part. Unlike parameter values, a
// variant's own images replace the whole list.
func effectiveImages(p *Part, env *Env) []EffectiveImage {
	list, source := p.Images, SourceOwn
	if len(list) == 0 && p.VariantOfID != nil {
		list, source = env.TemplateImages[*p.VariantOfID], SourceTemplate
	}
	out := make([]EffectiveImage, len(list))
	for i, im := range list {
		out[i] = EffectiveImage{Image: im, Source: source}
	}
	return out
}
