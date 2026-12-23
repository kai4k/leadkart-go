package hosttest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/audit"
)

type StrictWriterFake struct {
	Rows []audit.Entry
	Err  error
}

func (f *StrictWriterFake) WriteStrict(_ context.Context, e audit.Entry) error {
	if f.Err != nil {
		return f.Err
	}
	f.Rows = append(f.Rows, e)
	return nil
}
