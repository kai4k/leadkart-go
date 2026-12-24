// write_audit.go — the edge write audit (ADR 0087): every write a route of the API answered leaves one
// row in common.audit_log_entry, written once the handler returned and before the response is flushed
// (bounded by authn.AuditWriteTimeout), naming who acted (person, membership, the act chain), in which
// company, the route pattern and the ids in its path, the answer and its problem code. An operator's
// write into a foreign company is the same one row, written as the platform-access row with the reason
// (ADR 0076 P4 as ADR 0087 amends it). No body is ever recorded.
package host

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
)

// NewWriteRecorder returns the [authn.WriteRecorder] the API installs around its mux. A failed
// or timed-out write increments leadkart.api.write_audit_write_failed (alert on it) and is logged at
// ERROR; the answer it describes is unchanged (its status and body are already written).
func NewWriteRecorder(w StrictAuditWriter, log *slog.Logger, meter metric.Meter) authn.WriteRecorder {
	failures, err := meter.Int64Counter("leadkart.api.write_audit_write_failed",
		metric.WithDescription("Edge write-audit rows that could not be written (ADR 0087); alert on any"))
	if err != nil {
		log.Error("write audit: cannot create the failure counter", "err", err)
	}
	return func(ctx context.Context, rec authn.WriteRecord) {
		entry, err := writeEntry(ctx, rec)
		if err == nil {
			err = w.WriteStrict(ctx, entry)
		}
		if err == nil {
			return
		}
		log.ErrorContext(ctx, "write audit: row not written",
			"person_id", rec.PersonID, "tenant_id", rec.TenantID, "route", rec.Route, "status", rec.Status, "err", err)
		if failures != nil {
			failures.Add(ctx, 1)
		}
	}
}

// writePayload is the payload of a write row: what the request was and how it was answered. Never a
// body, never a header value but the X-Command-Id and the scope reason.
type writePayload struct {
	Method       string            `json:"method"`
	Route        string            `json:"route"`
	PathIDs      map[string]string `json:"path_ids,omitzero"`
	Status       int               `json:"status"`
	Code         string            `json:"code,omitzero"`
	CommandID    string            `json:"command_id,omitzero"`
	MembershipID string            `json:"membership_id,omitzero"`
	// OperatorMembershipID is a foreign-scope write's operator membership (in the platform company).
	OperatorMembershipID string `json:"operator_membership_id,omitzero"`
	IsSuperUser          bool   `json:"is_super_user"`
	IsPlatform           bool   `json:"is_platform"`
	Reason               string `json:"reason,omitzero"`
	// Targets are the ids the handler vetted (authn.NoteWriteTarget).
	Targets map[string]string `json:"targets,omitzero"`
	// ClientSupplied names the ids the client chose (command_id, correlation_id): correlation hints,
	// never attribution (review AUD M-9).
	ClientSupplied []string `json:"client_supplied,omitzero"`
	// Stage is "before_routing" for a write the public chain refused before the mux (review AUD I-2).
	Stage string `json:"stage,omitzero"`
	// Suppressed, on a before-routing summary row, is how many more refused writes of the caller its
	// window left without a row (review AUD N-1).
	Suppressed int `json:"suppressed,omitzero"`
	// Format, Rows and Params are an export row's file (ADR 0092): the format, the rows that left and
	// the filters asked, never a free-text search.
	Format string            `json:"format,omitzero"`
	Rows   *int              `json:"rows,omitzero"`
	Params map[string]string `json:"params,omitzero"`
	// ExportRoute is the POST route that asked for a downloaded file (ADR 0094).
	ExportRoute string `json:"export_route,omitzero"`
}

func writeEntry(ctx context.Context, rec authn.WriteRecord) (audit.Entry, error) {
	return RowEntry(rec, uuidOrNil(httpmw.CorrelationIDFromContext(ctx)), clientSupplied(ctx, rec))
}

// summaryEntry is the row of a before-routing summary (review AUD N2-2): the stage's own row, so it
// carries no request's correlation id and nothing the client supplied, whichever request wrote it. Its
// id is derived from its person and window (a UUIDv5), so a batch sent again after an error that hid
// its commit writes nothing twice (review AUD N3-1); it occurred at its window's last refusal (N3-3).
func summaryEntry(rec authn.WriteRecord) (audit.Entry, error) {
	e, err := RowEntry(rec, uuid.Nil, nil)
	if err != nil {
		return audit.Entry{}, err
	}
	e.ID = SummaryRowID(rec.PersonID, rec.SummaryWindow)
	return e, nil
}

// SummaryRowID names the summary row of one person's one window: the same inputs, the same id.
func SummaryRowID(person string, window time.Time) uuid.UUID {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("urn:leadkart:audit:before-routing-summary:"+person+":"+window.UTC().Format(time.RFC3339Nano)))
}

// RowEntry is rec as its audit row, with the correlation it carries.
func RowEntry(rec authn.WriteRecord, correlation uuid.UUID, supplied []string) (audit.Entry, error) {
	body := writePayload{
		Method: rec.Method, Route: rec.Route, PathIDs: rec.PathIDs, Status: rec.Status, Code: rec.Code, CommandID: rec.CommandID,
		MembershipID: rec.MembershipID, OperatorMembershipID: rec.OperatorMembershipID, IsSuperUser: rec.IsSuperUser,
		IsPlatform: rec.IsPlatform, Reason: rec.ScopeReason, Targets: rec.Targets, ClientSupplied: supplied,
		Stage: stageOf(rec), Suppressed: rec.Suppressed,
	}
	succeeded := rec.Status >= http.StatusOK && rec.Status < http.StatusMultipleChoices
	aborted := rec.Export != nil && rec.Export.Aborted
	if ex := rec.Export; ex != nil {
		body.Format, body.Params, body.ExportRoute = ex.Format, ex.Params, ex.Route
		// a refused export sent nothing: it has no row count
		if succeeded || ex.Rows > 0 {
			body.Rows = &ex.Rows
		}
	}
	// a file cut short after its headers left answered 200 and is no success
	if aborted {
		body.Code, succeeded = tablehttp.CodeExportAborted, false
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return audit.Entry{}, err
	}
	action := audit.ActionAPIWrite
	switch {
	case rec.IsExport:
		action = audit.ActionAPIExport
	case rec.Scoped:
		action = audit.ActionPlatformScopeWrite
	}
	e := audit.Entry{
		Action:        action,
		UserID:        uuidOrNil(rec.PersonID),
		TenantID:      uuidOrNil(rec.TenantID),
		CorrelationID: correlation,
		OccurredAtUTC: rec.OccurredAt, // zero but on a summary: the writer stamps its own time
		Duration:      rec.Duration,
		Succeeded:     succeeded,
		Payload:       payload,
		ActOperatorID: uuidOrNil(rec.ActOperatorID),
		ActSessionID:  uuidOrNil(rec.ActSessionID),
		ActReason:     rec.ActReason,
	}
	if !succeeded {
		e.FailureReason = body.Code
		if e.FailureReason == "" {
			e.FailureReason = "http_" + strconv.Itoa(rec.Status)
		}
	}
	return e, nil
}

// uuidOrNil parses an id the gates verified; anything else is absent (SQL NULL) rather than a lost row.
func uuidOrNil(s string) uuid.UUID {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil
	}
	return id
}

// clientSupplied names the ids of the row the client chose rather than the server: the X-Command-Id
// (always the client's) and the correlation id when the client sent it.
func clientSupplied(ctx context.Context, rec authn.WriteRecord) []string {
	var out []string
	if rec.CommandID != "" {
		out = append(out, "command_id")
	}
	if httpmw.CorrelationIDFromClient(ctx) {
		out = append(out, "correlation_id")
	}
	return out
}

// stageOf marks a row the public chain refused before routing.
func stageOf(rec authn.WriteRecord) string {
	if rec.BeforeRouting {
		return "before_routing"
	}
	return ""
}

// refusalAuditWriter writes rows one at a time and a batch in one statement, returning the database
// error ([audit.Writer.WriteStrict], [audit.Writer.WriteStrictMany]).
type refusalAuditWriter interface {
	StrictAuditWriter
	WriteStrictMany(ctx context.Context, entries []audit.Entry) error
}

// newSummaryRecorder returns the recorder of the before-routing summary rows (review AUD N2-2, N2-3,
// N3-1): one sweep's rows in one statement, each without any request's correlation and named by its
// person and window, so a re-send after an ambiguous failure writes nothing twice. A failed batch is
// logged at ERROR; the stage counts its rows once on
// leadkart.api.write_refused_before_routing_summary_deferred (alert on it) and sends them again at the
// next sweep, so no per-attempt counter counts the same rows again.
func newSummaryRecorder(w refusalAuditWriter, log *slog.Logger) authn.SummaryRecorder {
	return func(ctx context.Context, rows []authn.WriteRecord) error {
		entries := make([]audit.Entry, 0, len(rows))
		for _, rec := range rows {
			e, err := summaryEntry(rec)
			if err != nil {
				return err
			}
			entries = append(entries, e)
		}
		err := w.WriteStrictMany(ctx, entries)
		if err != nil {
			log.ErrorContext(ctx, "write audit: summary rows not written, sent again at the next sweep", "rows", len(rows), "err", err)
		}
		return err
	}
}

// NewRefusalAudit returns the public chain's audit of the writes it refuses before the mux (review AUD
// I-2, N-1 and N2-1..N2-3, ADR 0087 decision 5): a verified, current caller's refused write is one
// api.write row (stage before_routing) through the same recorder as every other write, within a
// per-person budget and a cap on concurrent inserts; past either it increments
// leadkart.api.write_refused_before_routing_suppressed by reason (budget, busy; dropped counts a
// summary row dropped at authn.RefusalSummaryPendingMax). A refusal with no current caller (no token,
// or a revoked, suspended or signed-out one, judged by stamps) leaves no row and increments
// leadkart.api.write_refused_before_routing_anonymous by status, so a flood never becomes a flood of
// rows. The windows' summary rows are written a sweep at a time in one statement; rows a failed sweep
// carried to the next increment leadkart.api.write_refused_before_routing_summary_deferred.
// routes is the live mux's route table.
func NewRefusalAudit(w refusalAuditWriter, log *slog.Logger, meter metric.Meter, verifier authn.Verifier, stamps authn.StampValidator,
	routes *RouteIndex, now func() time.Time,
) httpmw.Middleware {
	anonymous, err := meter.Int64Counter("leadkart.api.write_refused_before_routing_anonymous",
		metric.WithDescription("Writes refused before routing with no verifiable caller: counted, never audited (ADR 0087 decision 5)"))
	if err != nil {
		log.Error("write audit: cannot create the anonymous refusal counter", "err", err)
	}
	count := func(ctx context.Context, status int) {
		if anonymous != nil {
			anonymous.Add(ctx, 1, metric.WithAttributes(attribute.Int("http.response.status_code", status)))
		}
	}
	suppressed, err := meter.Int64Counter("leadkart.api.write_refused_before_routing_suppressed",
		metric.WithDescription("Verified callers' writes refused before routing left without a row: over the per-person budget, or no free insert slot; reason=dropped counts summary rows dropped at the pending cap (ADR 0087 decision 5)"))
	if err != nil {
		log.Error("write audit: cannot create the suppressed refusal counter", "err", err)
	}
	suppress := func(ctx context.Context, reason string) {
		if suppressed != nil {
			suppressed.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
		}
	}
	deferredRows, err := meter.Int64Counter("leadkart.api.write_refused_before_routing_summary_deferred",
		metric.WithDescription("Before-routing summary rows a failed sweep carried to the next one, each row once (ADR 0087 decision 5); alert on any"))
	if err != nil {
		log.Error("write audit: cannot create the deferred summary counter", "err", err)
	}
	deferSummaries := func(ctx context.Context, rows int) {
		if deferredRows != nil {
			deferredRows.Add(ctx, int64(rows))
		}
	}
	return authn.AuditRefusalsBeforeRouting(authn.RefusalAuditConfig{
		Verifier: verifier, Stamps: stamps, RouteOf: routes.route, Record: NewWriteRecorder(w, log, meter),
		RecordSummaries: newSummaryRecorder(w, log), Anonymous: count, Suppressed: suppress,
		SummariesDeferred: deferSummaries, Now: now,
	})
}
