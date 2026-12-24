// Package external applies the complete desired state of an external source:
// partbook compares it with what the source owns and creates, updates,
// activates, deactivates or deletes.
//
// The final state is validated as a whole and only then written. The
// single-object operations check every intermediate state, so valid changes
// (two names swapped, a template's choices changed together with the values)
// would be refused; the rules themselves are theirs (the Build and Check
// functions of internal/catalog, internal/parts and internal/sourcing).
//
// A Preview and an Apply take the same path, writes included, in one
// transaction, which a Preview aborts.
//
// Concurrency with normal writes. Those cannot change a managed document; they
// can only add references to one, and every write that does so calls
// store.LockReferenced on the target. A run writes (and so conflicts on) every
// document whose new state depends on who refers to it: the ones it deletes,
// a template whose values it re-checks, a company losing a role, a part that
// changes unit, category or isTemplate, and every category whose ancestorIds
// it rewrites, also partbook-managed ones. One of the two transactions then
// retries and sees the other's result. Uniqueness is backed by the indexes.
// Two applies of one source conflict on the source's record.
package external

import (
	"context"
	"errors"
	"regexp"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/store"
)

// Limits of source names, keys and paths.
const (
	MaxSourceLen = 50
	MaxKeyLen    = 100
	MaxPathLen   = 500
)

var keyRE = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

// Service applies external sources.
type Service struct{ st *store.Store }

// New returns a Service on st.
func New(st *store.Store) *Service { return &Service{st: st} }

// Version returns the version of source, which Apply needs: 0 before its
// first apply that changed something.
func (s *Service) Version(ctx context.Context, source string) (int, error) {
	if err := checkSource(source); err != nil {
		return 0, err
	}
	return s.st.SourceVersion(ctx, source)
}

// Preview reports what Apply would do, without writing anything.
func (s *Service) Preview(ctx context.Context, actor store.Actor, source string, state State) (*Report, error) {
	return s.run(ctx, actor, source, nil, state)
}

// Apply makes the data of source equal to state. version is the source's
// version the caller read (412 version_conflict when it has moved on). A
// report with errors means nothing was written. A returned error is a failure
// of the request as a whole: 400 for the source name, 412, 409 duplicate when
// a concurrent writer took a unique value, or 500.
func (s *Service) Apply(ctx context.Context, actor store.Actor, source string, version int, state State) (*Report, error) {
	return s.run(ctx, actor, source, &version, state)
}

func checkSource(source string) error {
	if len(source) > MaxSourceLen || !keyRE.MatchString(source) {
		var f domain.FieldErrors
		f.Add("source", domain.FieldInvalid, "must be at most 50 lowercase letters and digits, separated by . _ or -")
		return f.Err()
	}
	return nil
}

var (
	errAbort = errors.New("external: abort transaction")
	// errRetry restarts a run that lost the race to create the source record.
	errRetry = errors.New("external: retry")
)

// run is Preview when version is nil, else Apply.
func (s *Service) run(ctx context.Context, actor store.Actor, source string, version *int, state State) (*Report, error) {
	if err := checkSource(source); err != nil {
		return nil, err
	}
	dryRun := version == nil
	for attempt := 0; ; attempt++ {
		var rep *Report
		// The driver may run the callback again, so it builds all state anew.
		err := s.st.WithTransaction(ctx, func(ctx context.Context) error {
			rep = nil
			var base int
			var err error
			if dryRun {
				base, err = s.st.SourceVersion(ctx, source)
			} else {
				base, err = s.st.LockSource(ctx, source)
				if mongo.IsDuplicateKeyError(err) {
					return errRetry
				}
			}
			if err != nil {
				return err
			}
			if !dryRun && base != *version {
				return apierr.VersionConflict(base)
			}
			r := newRun(s.st, actor, source)
			changed, err := r.execute(ctx, state)
			if err != nil {
				return err
			}
			rep = r.report(base, dryRun)
			if dryRun || rep.Failed() {
				return errAbort
			}
			if changed {
				rep.Version = base + 1
				return s.st.SetSourceVersion(ctx, source, rep.Version)
			}
			return nil
		})
		switch {
		case errors.Is(err, errRetry) && attempt < 3:
		case err != nil && !errors.Is(err, errAbort):
			return nil, err
		default:
			return rep, nil
		}
	}
}
