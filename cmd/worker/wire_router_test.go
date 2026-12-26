package main

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
	"github.com/riverqueue/river"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	crmjobs "github.com/leadkart/leadkart-go/internal/crm/app/jobs"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	importssubscribers "github.com/leadkart/leadkart-go/internal/imports/ports/subscribers"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	notificationssubscribers "github.com/leadkart/leadkart-go/internal/notifications/ports/subscribers"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
)

// registeredHandlerNames wires every module as the worker does and registers its handlers on a router through
// [registerHandlers]: the names the router would run, read from the router itself.
func registeredHandlerNames(t *testing.T, workers *river.Workers) []string {
	t.Helper()
	modules, deps := wiredModulesOn(t, workers)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pubsub := gochannel.NewGoChannel(gochannel.Config{}, watermill.NewSlogLogger(log))
	t.Cleanup(func() { _ = pubsub.Close() })
	var handlers = modules[0].handlers[:0:0]
	var replaySafe []string
	for _, m := range modules {
		handlers = append(handlers, m.handlers...)
	}
	replaySafe = messaging.ReplaySafeHandlerNames(handlers)
	router, err := messaging.NewRouter(messaging.Deps{
		Subscriber: pubsub, Publisher: pubsub, Logger: log,
		IdempotencyInbox: messaging.NewIdempotentReceiver(deps.Pool),
		AuditWriter:      audit.NewWriter(deps.Pool, log, time.Now),
		DeadLetters:      messaging.NewDeadLetterWriter(deps.Pool, log, time.Now, replaySafe),
		Retry:            messaging.DefaultRetry,
	})
	if err != nil {
		t.Fatal(err)
	}
	processor, err := messaging.NewEventProcessor(router.RawRouter(), pubsub, watermill.NewSlogLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	if err := registerHandlers(router, processor, handlers); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range router.RawRouter().Handlers() {
		names = append(names, name)
	}
	return names
}

// Plan W3 lists 3 review I7, fix wave 2 F5: the CRM handlers that keep the lists true are on the router the worker
// runs (not merely named in the source: `_ = crmsubscribers.LeadLostHandlers(x)` builds them and registers none), and
// the due-reminder scan is a worker of the river set (registering its kind again is refused).
func TestWiring_TheCrmListHandlersAreOnTheRouterAndTheScanIsAWorker(t *testing.T) {
	t.Parallel()
	workers := river.NewWorkers()
	names := registeredHandlerNames(t, workers)
	for _, want := range []string{
		crmsubscribers.HandlerLeadLastContacted, crmsubscribers.HandlerLeadNextFollowUp, crmsubscribers.HandlerLeadNextFollowUpSent,
		crmsubscribers.HandlerLeadNextFollowUpCancelled, crmsubscribers.HandlerLeadNextFollowUpReassigned,
		crmsubscribers.HandlerLeadNextFollowUpRescheduled, crmsubscribers.HandlerLeadLostReminders, crmsubscribers.HandlerReminderLeadOwner,
		crmsubscribers.HandlerCreateCallbackReminder, crmsubscribers.HandlerRouteRegisteredLeads, crmsubscribers.HandlerAssignRoutedLead, crmsubscribers.HandlerFirstCallReminder,
	} {
		if !slices.Contains(names, want) {
			t.Errorf("the router holds no handler %q", want)
		}
	}
	if err := river.AddWorkerSafely(workers, &sameKindWorker{}); err == nil {
		t.Error("the due-reminder scan is not a worker of the set: registering its kind again must be refused")
	}
}

// Without these no import chunk reaches the import log, a product stays unlinked from a late maker, a
// customer from a late owner, a cheque pays no token, an invoice is never owed and no notice is raised.
func TestWiring_TheProcessHandlersAreOnTheRouter(t *testing.T) {
	t.Parallel()
	names := registeredHandlerNames(t, river.NewWorkers())
	for _, want := range []string{
		importssubscribers.HandlerProductsImported, importssubscribers.HandlerBatchesImported,
		inventorysubscribers.HandlerMakerRelink, inventorysubscribers.HandlerMakerRelinkProducts, inventorysubscribers.HandlerMakerRelinkBatches,
		crmsubscribers.HandlerOwnerRelinkMembers, crmsubscribers.HandlerOwnerRelinkProfile, crmsubscribers.HandlerOwnerRelinkReactivated,
		crmsubscribers.HandlerOwnerRelinkCustomers, crmsubscribers.HandlerOwnerRelinkLeads, crmsubscribers.HandlerOwnerRelinkEmailChanged,
		orderssubscribers.HandlerTakeChequeToken, orderssubscribers.HandlerReturnChequeToken, orderssubscribers.HandlerOpenInvoiceReceivable,
		notificationssubscribers.HandlerReminderDue, notificationssubscribers.HandlerLeadConverted,
	} {
		if !slices.Contains(names, want) {
			t.Errorf("the router holds no handler %q", want)
		}
	}
}

// sameKindWorker is a second worker of the due-scan's kind: the set refuses it when the real one is registered.
type sameKindWorker struct {
	river.WorkerDefaults[crmjobs.ReminderDueScanJob]
}

func (*sameKindWorker) Work(context.Context, *river.Job[crmjobs.ReminderDueScanJob]) error {
	return nil
}
