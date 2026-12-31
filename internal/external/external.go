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
// A record may take over an object that partbook manages (see Adopt). It is
// then treated as a stored object of the source, and always written.
//
// Concurrency with normal writes. An adopted document is written, filtered on
// the version that was read, so one of the two transactions retries and sees
// the other's result. Those writes cannot change a managed document; they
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
	"time"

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

// Limits of the nested lists of a record (besides sourcing.MaxAliases): the
// request limits alone do not bound the work of a run.
const (
	MaxCategoryDepth      = 50 // categories from the root down; a root is 1
	MaxCategoryParameters = 500
	MaxPartParameters     = 500
	MaxChoices            = 1000
)

var keyRE = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

// Service applies external sources.
type Service struct {
	st *store.Store
	// TxnLifetime is MongoDB's transactionLifetimeLimitSeconds. A run whose
	// transaction took this long is given up instead of repeated.
	TxnLifetime time.Duration
}

// New returns a Service on st, assuming MongoDB's default transaction lifetime.
func New(st *store.Store) *Service { return &Service{st: st, TxnLifetime: time.Minute} }

// ValidSourceName reports whether name may name an external source.
func ValidSourceName(name string) bool { return len(name) <= MaxSourceLen && keyRE.MatchString(name) }

// Version returns the version of source, which Apply needs: 1 before its
// first apply that changed something.
func (s *Service) Version(ctx context.Context, source string) (int, error) {
	if err := checkSource(source); err != nil {
		return 0, err
	}
	return s.st.SourceVersion(ctx, source)
}

// Preview reports what Apply would do, without writing anything. maxRemovals
// is only repeated in the report. Like Apply it tries the writes, so it too can
// fail with 409 duplicate.
func (s *Service) Preview(ctx context.Context, actor store.Actor, source string, maxRemovals int, state State) (*Report, error) {
	return s.run(ctx, actor, source, nil, maxRemovals, state)
}

// Apply makes the data of source equal to state. version is the source's
// version the caller read (412 version_conflict when it has moved on). A
// report with errors means nothing was written. A returned error is a failure
// of the request as a whole: 400 for the source name, 412, 409
// too_many_removals when a report without errors would deactivate and delete
// more than maxRemovals records, 409 duplicate when a concurrent writer took a
// unique value or a unique index takes two values as equal that the checks do
// not (see folder), 504 when the transaction outlived its lifetime, or 500.
func (s *Service) Apply(ctx context.Context, actor store.Actor, source string, version, maxRemovals int, state State) (*Report, error) {
	return s.run(ctx, actor, source, &version, maxRemovals, state)
}

func checkSource(source string) error {
	if !ValidSourceName(source) {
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
	// errTooSlow stops the driver from repeating a run that cannot finish.
	errTooSlow = errors.New("external: the transaction outlived its lifetime")
)

// codeTransactionTooOld is TransactionExceededLifetimeLimitSeconds, the error
// of an operation that MongoDB interrupts when the transaction expires. An
// expiry between two operations shows as a transient NoSuchTransaction, which
// the driver answers by running the transaction again.
const codeTransactionTooOld = 290

// timedOut turns the error of an expired transaction into 504.
func timedOut(err error) error {
	var se mongo.ServerError
	if errors.Is(err, errTooSlow) || errors.As(err, &se) && se.HasErrorCode(codeTransactionTooOld) {
		e := apierr.UpstreamTimeout(err)
		e.Message = "the database transaction timed out; the state may be too large to apply"
		return e
	}
	return err
}

// run is Preview when version is nil, else Apply.
func (s *Service) run(ctx context.Context, actor store.Actor, source string, version *int, maxRemovals int, state State) (*Report, error) {
	if err := checkSource(source); err != nil {
		return nil, err
	}
	dryRun := version == nil
	for attempt := 0; ; attempt++ {
		var rep *Report
		var started time.Time
		// The driver may run the callback again, so it builds all state anew.
		err := s.st.WithTransaction(ctx, func(ctx context.Context) error {
			if !started.IsZero() && time.Since(started) >= s.TxnLifetime {
				return errTooSlow
			}
			started = time.Now()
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
			rep.MaxRemovals = maxRemovals
			if dryRun || rep.Failed() {
				return errAbort
			}
			// Judged here, on the stored data that would be changed.
			if rep.Removals > maxRemovals {
				return apierr.TooManyRemovals(rep.Removals, maxRemovals)
			}
			if changed {
				if err := r.refreshSearch(ctx); err != nil {
					return err
				}
				rep.Version = base + 1
				return s.st.SetSourceVersion(ctx, source, rep.Version)
			}
			return nil
		})
		switch {
		case errors.Is(err, errRetry) && attempt < 3:
		case err != nil && !errors.Is(err, errAbort):
			return nil, timedOut(err)
		default:
			return rep, nil
		}
	}
}
