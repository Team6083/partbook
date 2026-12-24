package sourcing

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/store"
)

// What the include query parameter of the list endpoints adds to their items.
// Each loader runs a fixed number of queries for a whole page.

// PartSummary is the part of a manufacturer or supplier part (include=part).
type PartSummary struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// ManufacturerPartSummary is a manufacturer part of a part
// (include=manufacturerParts of the part lists).
type ManufacturerPartSummary struct {
	ID      string         `json:"id"`
	MPN     string         `json:"mpn"`
	Company CompanySummary `json:"company"`
}

// CompanySummary is the company of a ManufacturerPartSummary.
type CompanySummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ActiveManufacturerParts returns the active manufacturer parts of each of the
// parts partIDs, ordered as in GET /parts/{id}/manufacturer-parts; a part
// without any has an empty list. One whose company no longer exists (deleted
// between the two queries) is left out.
func ActiveManufacturerParts(ctx context.Context, st *store.Store, partIDs []bson.ObjectID) (map[bson.ObjectID][]ManufacturerPartSummary, error) {
	out := make(map[bson.ObjectID][]ManufacturerPartSummary, len(partIDs))
	if len(partIDs) == 0 {
		return out, nil
	}
	for _, id := range partIDs {
		out[id] = []ManufacturerPartSummary{}
	}
	cur, err := st.DB.Collection(store.ManufacturerParts).Find(ctx,
		bson.D{{Key: "partId", Value: bson.D{{Key: "$in", Value: partIDs}}}, {Key: "status", Value: store.StatusActive}},
		options.Find().SetSort(mpnOrder()).SetCollation(ciCollation()).
			SetProjection(bson.D{{Key: "partId", Value: 1}, {Key: "companyId", Value: 1}, {Key: "mpn", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var mps []ManufacturerPart
	if err := cur.All(ctx, &mps); err != nil {
		return nil, err
	}
	if len(mps) == 0 {
		return out, nil
	}
	companyIDs := make([]bson.ObjectID, len(mps))
	for i, m := range mps {
		companyIDs[i] = m.CompanyID
	}
	cur, err = st.DB.Collection(store.Companies).Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: companyIDs}}}},
		options.Find().SetProjection(bson.D{{Key: "name", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var companies []Company
	if err := cur.All(ctx, &companies); err != nil {
		return nil, err
	}
	names := make(map[bson.ObjectID]string, len(companies))
	for _, c := range companies {
		names[c.ID] = c.Name
	}
	for _, m := range mps {
		if name, ok := names[m.CompanyID]; ok {
			out[m.PartID] = append(out[m.PartID], ManufacturerPartSummary{
				ID: m.ID.Hex(), MPN: m.MPN, Company: CompanySummary{ID: m.CompanyID.Hex(), Name: name},
			})
		}
	}
	return out, nil
}

// partSummaries returns the parts among ids that exist, whatever their status.
func (s *Service) partSummaries(ctx context.Context, ids []bson.ObjectID) (map[bson.ObjectID]*PartSummary, error) {
	out := make(map[bson.ObjectID]*PartSummary, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	cur, err := s.st.DB.Collection(store.Parts).Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		options.Find().SetProjection(bson.D{{Key: "name", Value: 1}, {Key: "status", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var ps []struct {
		ID     bson.ObjectID `bson:"_id"`
		Name   string        `bson:"name"`
		Status string        `bson:"status"`
	}
	if err := cur.All(ctx, &ps); err != nil {
		return nil, err
	}
	for _, p := range ps {
		out[p.ID] = &PartSummary{ID: p.ID.Hex(), Name: p.Name, Status: p.Status}
	}
	return out, nil
}
