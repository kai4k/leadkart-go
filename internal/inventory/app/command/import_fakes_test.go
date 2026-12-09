package command_test

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// fakeLedger is the imports module's ledger as a kind sees it, in memory: what earlier imports
// claimed, per kind, and every Land a commit ran.
type fakeLedger struct {
	known map[bulkimport.Kind]map[string]bulkimport.Known
	lands []landCall
}

type landCall struct {
	importID uuid.UUID
	kind     bulkimport.Kind
	actor    bulkimport.Actor
	landing  bulkimport.Landing
}

func newFakeLedger() *fakeLedger {
	return &fakeLedger{known: map[bulkimport.Kind]map[string]bulkimport.Known{}}
}

// claimed records key of kind as landed by an earlier import, with its record.
func (l *fakeLedger) claimed(kind bulkimport.Kind, key, recordID string) {
	if l.known[kind] == nil {
		l.known[kind] = map[string]bulkimport.Known{}
	}
	l.known[kind][key] = bulkimport.Known{RecordID: recordID, ImportID: uuid.New()}
}

func (l *fakeLedger) Known(_ context.Context, _ tenancy.ID, kind bulkimport.Kind, keys []string) (map[string]bulkimport.Known, error) {
	out := map[string]bulkimport.Known{}
	for _, k := range keys {
		if v, ok := l.known[kind][k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (l *fakeLedger) Land(_ context.Context, _ tenancy.ID, importID uuid.UUID, kind bulkimport.Kind, actor bulkimport.Actor, landing bulkimport.Landing) (int, error) {
	l.lands = append(l.lands, landCall{importID: importID, kind: kind, actor: actor, landing: landing})
	if l.known[kind] == nil {
		l.known[kind] = map[string]bulkimport.Known{}
	}
	for k, id := range landing.Claims {
		l.known[kind][k] = bulkimport.Known{RecordID: id, ImportID: importID}
	}
	return len(landing.Holds), nil
}

// heldKeys is the source keys the last Land held, in order.
func (l *fakeLedger) heldKeys() []string {
	if len(l.lands) == 0 {
		return nil
	}
	var out []string
	for _, h := range l.lands[len(l.lands)-1].landing.Holds {
		out = append(out, h.SourceKey)
	}
	return out
}

// fakeSuppliers answers the supplier facts of a fixed list.
type fakeSuppliers struct{ list []command.SupplierFact }

func (s fakeSuppliers) Facts(_ context.Context, _ tenant.ID, ids, names []string) (command.SupplierFactSet, error) {
	out := command.SupplierFactSet{ByID: map[string]command.SupplierFact{}, ByName: map[string]command.SupplierFact{}}
	for _, f := range s.list {
		if slices.Contains(ids, f.ID) {
			out.ByID[f.ID] = f
		}
		for _, n := range names {
			if strings.EqualFold(strings.TrimSpace(n), f.Name) {
				out.ByName[n] = f
			}
		}
	}
	return out, nil
}

// fakeEvents keeps the events a chunk enqueued.
type fakeEvents struct{ got []integrationevents.Event }

func (e *fakeEvents) EnqueueInTx(_ context.Context, events ...integrationevents.Event) error {
	e.got = append(e.got, events...)
	return nil
}

// openBudget never runs out.
type openBudget struct{}

func (openBudget) Allow(string) (bool, time.Duration) { return true, 0 }

// spentBudget is always out.
type spentBudget struct{}

func (spentBudget) Allow(string) (bool, time.Duration) { return false, time.Second }

func states(res bulkimport.LandingResult) []bulkimport.State {
	out := make([]bulkimport.State, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, r.State)
	}
	return out
}
