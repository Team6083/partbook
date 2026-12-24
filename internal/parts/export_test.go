package parts

// SetListLimits lowers the batch size and the param sort cap of List.
func SetListLimits(s *Service, batchSize, paramSortCap int) {
	s.listBatchSize, s.paramSortCap = batchSize, paramSortCap
}
