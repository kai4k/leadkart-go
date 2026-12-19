// arch-test:no-synctest — the heap sampler measures real time.
package tablehttp

import (
	"io"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// BenchmarkWriteBook is the measurement behind [MaxXLSXRows] (ADR 0092): the peak heap, the time and
// the file size of one workbook of 15 columns. Run it with -benchtime=1x.
func BenchmarkWriteBook(b *testing.B) {
	kinds := []Kind{
		KindText, KindText, KindText, KindText, KindText, KindText, KindText, KindText,
		KindMoney, KindMoney, KindMoney, KindQuantity, KindQuantity, KindDate, KindDate,
	}
	columns := make([]ColumnMeta, len(kinds))
	for i, k := range kinds {
		columns[i] = ColumnMeta{Key: "c" + strconv.Itoa(i), Label: "Column " + strconv.Itoa(i), Kind: k}
	}
	day := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for _, rows := range []int{10_000, 25_000, 50_000, 100_000} {
		b.Run(strconv.Itoa(rows), func(b *testing.B) { // arch-test:serial — a benchmark measures alone.
			for b.Loop() {
				var size countingWriter
				peak := peakHeap(func() {
					err := writeBook(&size, []sheet{{name: "Rows", columns: columns, rows: func(add func([]Cell) error) error {
						cells := make([]Cell, len(kinds))
						for n := range rows {
							for i, k := range kinds {
								switch k {
								case KindText:
									cells[i] = Text("Party " + strconv.Itoa(n*31+i) + " Pharma LLP")
								case KindMoney:
									cells[i] = Money(int64(n*997 + i))
								case KindQuantity:
									cells[i] = Quantity(int64(n + i))
								case KindDate:
									cells[i] = Date(day.AddDate(0, 0, -(n % 365)))
								}
							}
							if err := add(cells); err != nil {
								return err
							}
						}
						return nil
					}}})
					if err != nil {
						b.Fatal(err)
					}
				})
				b.ReportMetric(float64(peak)/(1<<20), "peak-MiB")
				b.ReportMetric(float64(size)/(1<<20), "file-MiB")
			}
		})
	}
}

type countingWriter int64

func (c *countingWriter) Write(p []byte) (int, error) {
	*c += countingWriter(len(p))
	return len(p), nil
}

var _ io.Writer = (*countingWriter)(nil)

// peakHeap is the most the heap held over its start while run ran, sampled every 2 ms.
func peakHeap(run func()) uint64 {
	var m runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m)
	base, peak := m.HeapAlloc, m.HeapAlloc
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				var s runtime.MemStats
				runtime.ReadMemStats(&s)
				peak = max(peak, s.HeapAlloc)
			}
		}
	}()
	run()
	close(stop)
	<-done
	return peak - base
}
