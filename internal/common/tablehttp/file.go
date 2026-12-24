package tablehttp

import (
	"context"
	"fmt"
	"io"
)

// WriteFile writes a file whose bytes its module makes itself (a return file a government portal
// reads). load reads the data, no more than limit rows, and answers how many it holds; write writes
// it and answers the rows written.
func WriteFile[T any](ctx context.Context, w io.Writer, format Format, // arch-test:bare-any-generic — T is the module's own data; it is only handed from load to write.
	load func(ctx context.Context, limit int) (T, int, error),
	write func(ctx context.Context, w io.Writer, data T) (int, error),
) (int, error) {
	data, rows, err := load(ctx, maxRows(format)+1)
	if err != nil {
		return 0, fmt.Errorf("tablehttp: load file: %w", err)
	}
	if rows > maxRows(format) {
		return 0, errOverCap
	}
	return write(ctx, w, data)
}
