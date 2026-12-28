package sourcing

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/search"
	"github.com/team6083/partbook/internal/store"
)

// A manufacturer part and the supplier part of the same company can be created
// in one request (POST /parts/{id}/manufacturer-parts with supplierPart). The
// input types are separate from ManufacturerPartCreate and SupplierPartCreate
// so that imports and external sources do not accept supplierPart.

// supplierPartPrefix starts the field path of a field of supplierPart.
const supplierPartPrefix = "supplierPart."

// ManufacturerPartRequest is the body of POST /parts/{id}/manufacturer-parts.
type ManufacturerPartRequest struct {
	ManufacturerPartCreate
	SupplierPart *PairedSupplierPartCreate `json:"supplierPart"` // nil creates none
}

// PairedSupplierPartCreate is the supplierPart of ManufacturerPartRequest: a
// SupplierPartCreate without companyId (the request's) and manufacturerPartId
// (the new manufacturer part).
type PairedSupplierPartCreate struct {
	SKU          *string `json:"sku"`
	URL          *string `json:"url"`
	GTIN         *string `json:"gtin"`
	PackQuantity *string `json:"packQuantity"`
	PackUnit     *string `json:"packUnit"`
	Description  string  `json:"description"`
}

// ManufacturerPartCreated is the response of POST
// /parts/{id}/manufacturer-parts.
type ManufacturerPartCreated struct {
	ManufacturerPartView
	SupplierPart *SupplierPartView `json:"supplierPart,omitempty"` // only when one was requested
}

// CreateManufacturerPartWithSupplierPart is CreateManufacturerPart that, when
// in.SupplierPart is not nil, also creates the supplier part of the same
// company that points at the new manufacturer part (else the second result is
// nil). Both and their audit events are written in one transaction or not at
// all.
//
// The rules of CreateManufacturerPart and CreateSupplierPart apply, and the
// company must be both a manufacturer and a supplier. The field errors of both
// inputs are reported together; errors of the supplier part name its fields
// supplierPart.<field> (see inSupplierPart). When both mpn and sku collide,
// only the mpn is reported.
func (s *Service) CreateManufacturerPartWithSupplierPart(ctx context.Context, actor store.Actor, partID string, in ManufacturerPartRequest) (*ManufacturerPart, *SupplierPart, error) {
	pid, err := parsePartID(partID)
	if err != nil {
		return nil, nil, err
	}
	m, sp, err := buildPair(pid, in)
	if err != nil {
		return nil, nil, err
	}
	// The driver may run this again, so it only sets values that a new run
	// sets the same way or overwrites.
	err = s.st.WithTransaction(ctx, func(ctx context.Context) error {
		part, err := s.loadPart(ctx, pid)
		if err != nil {
			return err
		}
		if err := s.companyFor(ctx, m.CompanyID, roleManufacturer); err != nil {
			return err
		}
		if sp != nil {
			if err := s.companyFor(ctx, sp.CompanyID, roleSupplier); err != nil {
				return err
			}
			if sp.PackUnit != nil {
				if err := CheckPackUnitFits(part.Unit, *sp.PackUnit); err != nil {
					return inSupplierPart(err)
				}
			}
		}
		if err := s.st.Insert(ctx, manufacturerPartKind, actor, m); err != nil {
			return err
		}
		if sp != nil {
			sp.ManufacturerPartID = &m.ID
			if err := s.st.Insert(ctx, supplierPartKind, actor, sp); err != nil {
				return inSupplierPart(err)
			}
		}
		return search.Refresh(ctx, s.st, pid)
	})
	if err != nil {
		return nil, nil, err
	}
	return m, sp, nil
}

// buildPair validates in and returns the documents it describes; the supplier
// part is nil when none is requested. It reads and writes nothing.
func buildPair(pid bson.ObjectID, in ManufacturerPartRequest) (*ManufacturerPart, *SupplierPart, error) {
	m, merr := BuildManufacturerPart(pid, in.ManufacturerPartCreate)
	s := in.SupplierPart
	if s == nil {
		if merr != nil {
			return nil, nil, merr
		}
		return m, nil, nil
	}
	sp, serr := BuildSupplierPart(pid, SupplierPartCreate{
		CompanyID: in.CompanyID, SKU: s.SKU, URL: s.URL,
		GTIN: s.GTIN, PackQuantity: s.PackQuantity, PackUnit: s.PackUnit, Description: s.Description,
	})
	serr = inSupplierPart(serr)
	var f domain.FieldErrors
	for _, e := range invalidFields(merr) {
		f.Add(e.Field, e.Code, e.Message)
	}
	for _, e := range invalidFields(serr) {
		if e.Field != "companyId" { // already reported by the manufacturer part
			f.Add(e.Field, e.Code, e.Message)
		}
	}
	if err := f.Err(); err != nil {
		return nil, nil, err
	}
	if serr != nil { // a unit error, which field errors win over
		return nil, nil, serr
	}
	return m, sp, nil
}

// invalidFields returns the field errors of a 400 invalid_request.
func invalidFields(err error) []apierr.FieldError {
	var e *apierr.Error
	if !errors.As(err, &e) || e.Code != apierr.CodeInvalidRequest {
		return nil
	}
	fields, _ := e.Details["fields"].([]apierr.FieldError)
	return fields
}

// inSupplierPart turns an error about the supplier part into the error of a
// ManufacturerPartRequest: the fields in details.fields get the prefix
// supplierPart., except companyId, which is the request's own. A unit error,
// which names no field, gets one for supplierPart.packUnit. It returns a copy;
// other errors, including nil, are returned unchanged.
func inSupplierPart(err error) error {
	var e *apierr.Error
	if !errors.As(err, &e) {
		return err
	}
	if e.Code == apierr.CodeUnknownUnit || e.Code == apierr.CodeIncompatibleUnit {
		return e.WithDetails("fields", []apierr.FieldError{
			{Field: supplierPartPrefix + "packUnit", Code: domain.FieldInvalid, Message: e.Message},
		})
	}
	fields, ok := e.Details["fields"].([]apierr.FieldError)
	if !ok {
		return err
	}
	out := make([]apierr.FieldError, len(fields))
	for i, f := range fields {
		if f.Field != "companyId" {
			f.Field = supplierPartPrefix + f.Field
		}
		out[i] = f
	}
	return e.WithDetails("fields", out)
}
