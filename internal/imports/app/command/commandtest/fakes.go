// Package commandtest holds the in-memory fakes of the imports commands' ports (ADR 0062: fakes beside
// the code they stand in for).
package commandtest

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/integrationevents"
)

// FakeClaimedKeys is an in-memory [command.ClaimedKeys]; it keeps each company's keys apart, as the table does.
// Keys maps "company/kind/key" to its record.
type FakeClaimedKeys struct{ Keys map[string]string }

var _ command.ClaimedKeys = (*FakeClaimedKeys)(nil)

// NewFakeClaimedKeys returns an empty fake.
func NewFakeClaimedKeys() *FakeClaimedKeys { return &FakeClaimedKeys{Keys: map[string]string{}} }

func fakeKey(tid tenant.ID, kind bulkimport.Kind, key string) string {
	return tid.String() + "/" + string(kind) + "/" + key
}

// AddMissing satisfies [command.ClaimedKeys]: a key that is there keeps its record.
func (f *FakeClaimedKeys) AddMissing(_ context.Context, tid tenant.ID, kind bulkimport.Kind, claims []bulkimport.Claim) error {
	for _, c := range claims {
		if _, ok := f.Keys[fakeKey(tid, kind, c.SourceKey)]; !ok {
			f.Keys[fakeKey(tid, kind, c.SourceKey)] = c.RecordID
		}
	}
	return nil
}

// ListByKeys satisfies [command.ClaimedKeys].
func (f *FakeClaimedKeys) ListByKeys(_ context.Context, tid tenant.ID, kind bulkimport.Kind, keys []string) (map[string]string, error) {
	out := map[string]string{}
	for _, k := range keys {
		if rec, ok := f.Keys[fakeKey(tid, kind, k)]; ok {
			out[k] = rec
		}
	}
	return out, nil
}

// FakeOutbox is an in-memory [command.OutboxEnqueuer]: it keeps the events in the order enqueued.
type FakeOutbox struct{ Events []integrationevents.Event }

var _ command.OutboxEnqueuer = (*FakeOutbox)(nil)

// EnqueueInTx satisfies [command.OutboxEnqueuer].
func (f *FakeOutbox) EnqueueInTx(_ context.Context, events ...integrationevents.Event) error {
	f.Events = append(f.Events, events...)
	return nil
}
