package adapters

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/adapters/db"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// workItemColumns is the column set every WorkItem SELECT answers; each statement's row type has the
// same fields in the same order, so it converts to this one.
type workItemColumns = db.GetWorkItemByIDRow

// reviewRecord is one entry of the reviews column.
type reviewRecord struct {
	Decision workitem.Decision `json:"decision"`
	ActorID  string            `json:"actor_id"`
	Comment  string            `json:"comment,omitempty"`
	At       time.Time         `json:"at"`
}

func reviewsFromJSON(raw []byte) ([]workitem.Review, error) {
	var records []reviewRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("tasks repo: stored reviews invalid: %w", err)
	}
	var out []workitem.Review
	for _, r := range records {
		out = append(out, workitem.Review(r))
	}
	return out, nil
}

func reviewsToJSON(reviews []workitem.Review) ([]byte, error) {
	records := make([]reviewRecord, len(reviews))
	for i, r := range reviews {
		records[i] = reviewRecord(r)
	}
	return json.Marshal(records)
}

func snapshotFromColumns(row workItemColumns) (*workitem.WorkItem, error) {
	itype, err := workitem.ParseType(row.Type)
	if err != nil {
		return nil, fmt.Errorf("tasks repo: stored type %q invalid: %w", row.Type, err)
	}
	priority, err := workitem.ParsePriority(row.Priority)
	if err != nil {
		return nil, fmt.Errorf("tasks repo: stored priority %q invalid: %w", row.Priority, err)
	}
	state, err := workitem.ParseState(row.State)
	if err != nil {
		return nil, fmt.Errorf("tasks repo: stored state %q invalid: %w", row.State, err)
	}

	src := workitem.Source{
		Module:     row.SourceModule,
		EntityType: strFromPgOpt(row.SourceEntityType),
		EntityID:   strFromPgOpt(row.SourceEntityID),
	}

	reviews, err := reviewsFromJSON(row.Reviews)
	if err != nil {
		return nil, err
	}
	var occurrence time.Time
	if row.SeriesOccurrenceDate.Valid {
		occurrence = row.SeriesOccurrenceDate.Time
	}

	snap := workitem.Snapshot{
		ID:                     workitem.ID(pgconv.UUIDFromPg(row.ID).String()),
		TenantID:               tenancy.ID(pgconv.UUIDFromPg(row.TenantID).String()),
		Type:                   itype,
		Priority:               priority,
		State:                  state,
		Title:                  row.Title,
		Description:            row.Description,
		AssignedToMembershipID: uuidStringOrEmpty(row.AssignedToMembershipID),
		AssignedByMembershipID: uuidStringOrEmpty(row.AssignedByMembershipID),
		DueAt:                  pgconv.TimeFromPg(row.DueAt),
		CompletedAt:            pgconv.TimeFromPg(row.CompletedAt),
		CancelledAt:            pgconv.TimeFromPg(row.CancelledAt),
		CancellationReason:     row.CancellationReason,
		BatchID:                uuidStringOrEmpty(row.BatchID),
		Source:                 src,
		LeadID:                 uuidStringOrEmpty(row.LeadID),
		CreatedAt:              pgconv.TimeFromPg(row.CreatedAt),
		Version:                row.Version,
		CreatedByMembershipID:  uuidStringOrEmpty(row.CreatedByMembershipID),
		ReviewRequired:         row.ReviewRequired,
		ReviewerID:             uuidStringOrEmpty(row.ReviewerMembershipID),
		Reviews:                reviews,
		RemindBeforeMinutes:    int(row.RemindBeforeMinutes),
		RemindedAt:             pgconv.TimeFromPg(row.RemindedAt),
		SeriesID:               uuidStringOrEmpty(row.SeriesID),
		OccurrenceDate:         occurrence,
	}
	return workitem.UnmarshalFromDB(snap), nil
}

func getByIDRowToWorkItem(row db.GetWorkItemByIDRow) (*workitem.WorkItem, error) {
	return snapshotFromColumns(workItemColumns(row))
}

func getByIDForUpdateRowToWorkItem(row db.GetWorkItemByIDForUpdateRow) (*workitem.WorkItem, error) {
	return snapshotFromColumns(workItemColumns(row))
}

func openBySourceRowToWorkItem(row db.GetOpenWorkItemBySourceRow) (*workitem.WorkItem, error) {
	return snapshotFromColumns(workItemColumns(row))
}

func listRowToWorkItem(row db.ListWorkItemsPageRow) (*workitem.WorkItem, error) {
	return snapshotFromColumns(workItemColumns(row))
}

func overdueCandidateRowToWorkItem(row db.ListOverdueCandidatesRow) (*workitem.WorkItem, error) {
	return snapshotFromColumns(workItemColumns(row))
}
