package external_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/parts"
)

func TestImagesInTheState(t *testing.T) {
	e := newEnv(t)
	images := func(url string) external.State {
		s := base()
		if url != "" {
			part(&s, "r-template").Images = []external.Image{{URL: url, Alt: ptr("front")}}
		}
		return s
	}
	stored := func(key string) *parts.PartRead {
		t.Helper()
		return must(e.parts.Get(e.ctx, e.id(key).Hex()))(t)
	}
	action := func(rep *external.Report) string {
		for _, it := range rep.Items {
			if it.Key == "r-template" {
				return it.Action
			}
		}
		return ""
	}
	e.apply(images("https://example.com/1.png"))
	if v := stored("r-10k").EffectiveImages; len(v) != 1 || v[0].URL != "https://example.com/1.png" || v[0].Source != "template" {
		t.Errorf("variant: %+v", v)
	}
	// The report leaves unchanged records out.
	if a := action(e.apply(images("https://example.com/1.png"))); a != "" {
		t.Errorf("same state: %s", a)
	}
	rep := e.apply(images("https://example.com/2.png"))
	if a := action(rep); a != "update" || !strings.Contains(dumpJSON(rep), `"images[0].url"`) {
		t.Errorf("new URL: %s %s", a, dumpJSON(rep))
	}
	// Left out is none, as with every field.
	if a := action(e.apply(images(""))); a != "update" || len(stored("r-template").Images) != 0 {
		t.Errorf("removed: %s %+v", a, stored("r-template").Images)
	}

	bad := images("http://example.com/1.png")
	if got := dumpJSON(external.Check("repo", bad)); !strings.Contains(got, `"images[0].url"`) {
		t.Errorf("http: %s", got)
	}
	data, err := json.Marshal(external.Part{})
	if err != nil || strings.Contains(string(data), "images") {
		t.Errorf("an empty list must be left out: %s %v", data, err)
	}
}
