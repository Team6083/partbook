package app

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/team6083/partbook/internal/config"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/store"
)

// CheckVariants writes to out the variants that have own values which their
// template part does not list in variantParameters, and reports whether there
// are any. It never writes to the database.
func CheckVariants(ctx context.Context, cfg config.Config, out io.Writer) (found bool, err error) {
	st, err := store.Open(ctx, cfg.MongoURI)
	if err != nil {
		return false, err
	}
	defer func() { _ = st.Close(context.Background()) }()
	list, err := parts.New(st).UnlistedVariantValues(ctx)
	if err != nil {
		return false, err
	}
	var b strings.Builder
	for _, v := range list {
		fmt.Fprintf(&b, "variant %s %q of template part %s %q:", v.VariantID, v.VariantName, v.TemplatePartID, v.TemplatePartName)
		for i, p := range v.Parameters {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, " %q (%s)", p.Name, p.ID)
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "%d variants have values that their template part does not list in variantParameters\n", len(list))
	_, err = io.WriteString(out, b.String())
	return len(list) > 0, err
}
