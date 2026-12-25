package parts

import (
	"context"

	"github.com/team6083/partbook/internal/store"
)

// SetListLimits lowers the batch size and the param sort cap of List.
func SetListLimits(s *Service, batchSize, paramSortCap int) {
	s.listBatchSize, s.paramSortCap = batchSize, paramSortCap
}

// StoreOf returns the store of s.
func StoreOf(s *Service) *store.Store { return s.st }

// SetBatchRead runs f after each batch of parts that List reads.
func SetBatchRead(s *Service, f func()) { s.batchRead = f }

// Search runs the q filter of List and returns its error.
func Search(ctx context.Context, s *Service, q string) error {
	_, err := s.searchFilter(ctx, q)
	return err
}
