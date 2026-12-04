package api

import (
	"net/http"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/units"
)

type unitJSON struct {
	Symbol   string   `json:"symbol"`
	Category string   `json:"category"`
	Aliases  []string `json:"aliases"`
	IsBase   bool     `json:"isBase"`
}

type unitListResponse struct {
	Items []unitJSON `json:"items"`
}

// listUnits implements GET /units: the built-in unit table in table order.
func listUnits(w http.ResponseWriter, _ *http.Request) {
	all := units.All()
	items := make([]unitJSON, len(all))
	for i, u := range all {
		items[i] = unitJSON{Symbol: u.Symbol, Category: string(u.Category), Aliases: u.Aliases, IsBase: u.IsBase}
	}
	apierr.WriteJSON(w, http.StatusOK, unitListResponse{Items: items})
}
