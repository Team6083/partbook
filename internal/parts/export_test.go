package parts

import "github.com/team6083/partbook/internal/store"

// SetListLimits lowers the batch size and the param sort cap of List.
func SetListLimits(s *Service, batchSize, paramSortCap int) {
	s.listBatchSize, s.paramSortCap = batchSize, paramSortCap
}

// StoreOf returns the store of s.
func StoreOf(s *Service) *store.Store { return s.st }
