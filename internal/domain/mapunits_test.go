package domain

import (
	"errors"
	"testing"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/units"
)

func TestMapUnitsError(t *testing.T) {
	_, e1 := units.Normalize("MM")
	_, e2 := units.Compare(nil, "mm", nil, "g")
	_, e3 := units.ParseNumber("1/0")
	tests := []struct {
		err  error
		code string
	}{
		{e1, apierr.CodeUnknownUnit},
		{e2, apierr.CodeIncompatibleUnit},
		{e3, apierr.CodeInvalidValue},
	}
	for _, tt := range tests {
		var ae *apierr.Error
		if !errors.As(MapUnitsError(tt.err), &ae) || ae.Code != tt.code || ae.Status != 400 {
			t.Errorf("%v -> %v, want 400 %s", tt.err, ae, tt.code)
		}
	}
	other := errors.New("x")
	if MapUnitsError(other) != other {
		t.Error("foreign errors must pass through")
	}
}
