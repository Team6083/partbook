package api

import (
	"errors"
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

// unitsError maps an error from the units package to its API error: 400
// unknown_unit, incompatible_unit or invalid_value. Other errors are returned
// unchanged.
func unitsError(err error) error {
	var unk *units.UnknownUnitError
	switch {
	case errors.As(err, &unk):
		return apierr.UnknownUnit(unk.Unit)
	case errors.Is(err, units.ErrIncompatible):
		return apierr.IncompatibleUnit(err.Error())
	case errors.Is(err, units.ErrInvalidNumber):
		return apierr.InvalidValue(err.Error())
	}
	return err
}
