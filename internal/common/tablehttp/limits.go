package tablehttp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Limits bounds the exports of one process.
type Limits struct {
	// Slots is the exports the process runs at once, TenantSlots those of one
	// company among them, MemberSlots those of one member of it.
	Slots, TenantSlots, MemberSlots int
	// Deadline is the time one export has to be read to its end; Stall the time
	// a client has to take each piece of it, so one that stops reading frees its
	// slot long before the deadline.
	Deadline, Stall time.Duration
}

// DefaultLimits are the limits of ADR 0092.
func DefaultLimits() Limits {
	return Limits{Slots: ExportSlots, TenantSlots: TenantExportSlots, MemberSlots: MemberExportSlots, Deadline: ExportDeadline, Stall: ExportStall}
}

// Caller names who asks: the company the request reads (a platform caller's is
// the platform tenant) and the member. ok is false when the request carries no identity.
type Caller func(ctx context.Context) (tenantID tenancy.ID, memberID string, ok bool)

// gate counts the running exports.
type gate struct {
	mu      sync.Mutex
	running int
	tenants map[tenancy.ID]int
	members map[string]int
}

// enter takes a slot, or says which limit is full. leave gives the slot back.
func (g *gate) enter(l Limits, tenantID tenancy.ID, memberID string) (leave func(), full string) {
	member := string(tenantID) + "/" + memberID
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.members[member] >= l.MemberSlots:
		return nil, "your previous export is still running, try again shortly"
	case g.tenants[tenantID] >= l.TenantSlots:
		return nil, "your company has too many exports running, try again shortly"
	case g.running >= l.Slots:
		return nil, "too many exports are running, try again shortly"
	}
	g.running++
	g.tenants[tenantID]++
	g.members[member]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.running--
		drop(g.tenants, tenantID)
		drop(g.members, member)
	}, ""
}

func drop[K comparable](m map[K]int, key K) { // arch-test:bare-any-generic — K is either key of the gate's counts.
	if m[key]--; m[key] <= 0 {
		delete(m, key)
	}
}

// paceChunk is the most one socket deadline covers: a workbook arrives as one
// write of megabytes.
const paceChunk = 32 << 10

// paced writes a response under a socket deadline that rolls: every piece and
// every flush has stall to leave, none past end. Between them the deadline is
// end, so a slow page of the walk is not a stalled client. The socket deadline
// is wall-clock time, never the injected business clock.
type paced struct {
	w     io.Writer
	rc    *http.ResponseController
	stall time.Duration
	end   time.Time
	log   *slog.Logger
}

// set arms the socket deadline. A writer without deadlines still gets the file.
func (p *paced) set(at time.Time) {
	if err := p.rc.SetWriteDeadline(at); err != nil && !errors.Is(err, http.ErrNotSupported) {
		// send has warned once already; a client that left closes the connection
		p.log.Debug("export: write deadline", "err", err)
	}
}

func (p *paced) arm() {
	at := time.Now().Add(p.stall)
	if at.After(p.end) {
		at = p.end
	}
	p.set(at)
}

func (p *paced) Write(b []byte) (int, error) {
	defer p.set(p.end)
	written := 0
	for len(b) > 0 {
		p.arm()
		n, err := p.w.Write(b[:min(len(b), paceChunk)])
		written += n
		if err != nil {
			return written, err
		}
		b = b[n:]
	}
	return written, nil
}

func (p *paced) flush() error {
	p.arm()
	defer p.set(p.end)
	if err := p.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}
