package service

const (
	DefaultPageSize = 20
	MaxPageSize     = 100
)

// normalizePage applies pagination defaults: page >= 1, 1 <= size <= MaxPageSize.
// It returns the page, page size and the matching row offset.
func normalizePage(page, size int) (int, int, int) {
	page = max(page, 1)
	if size <= 0 {
		size = DefaultPageSize
	}
	size = min(size, MaxPageSize)
	return page, size, (page - 1) * size
}
