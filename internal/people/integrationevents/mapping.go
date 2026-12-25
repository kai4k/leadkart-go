package integrationevents

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/people/domain/attendance"
	"github.com/leadkart/leadkart-go/internal/people/domain/correction"
	"github.com/leadkart/leadkart-go/internal/people/domain/holiday"
	"github.com/leadkart/leadkart-go/internal/people/domain/workdaypolicy"
)

// FromDomainEvent translates a domain event; an unknown type is a programmer error and panics.
func FromDomainEvent(d any) (Event, error) {
	switch e := d.(type) {
	case workdaypolicy.Changed:
		tid, err := uuid.Parse(e.TenantID.String())
		if err != nil {
			return nil, fmt.Errorf("people integrationevents: tenant id: %w", err)
		}
		return WorkdayPolicyChangedV1{TenantIDClaim: tid, Version: e.Version, ChangedKeys: e.ChangedKeys, OccurredAtUTC: e.At.UTC()}, nil
	case holiday.Changed:
		tid, err := uuid.Parse(e.TenantID.String())
		if err != nil {
			return nil, fmt.Errorf("people integrationevents: tenant id: %w", err)
		}
		hid, err := uuid.Parse(string(e.ID))
		if err != nil {
			return nil, fmt.Errorf("people integrationevents: holiday id: %w", err)
		}
		return HolidayChangedV1{
			TenantIDClaim: tid, HolidayID: hid, OnDate: e.OnDate.Format(time.DateOnly),
			Change: string(e.Change), OccurredAtUTC: e.At.UTC(),
		}, nil
	case attendance.Started:
		ids, err := parseIDs(e.TenantID.String(), string(e.ID), e.Member)
		if err != nil {
			return nil, err
		}
		return DayStartedV1{
			TenantIDClaim: ids[0], DayID: ids[1], MembershipID: ids[2], BusinessDate: e.BusinessDate.Format(time.DateOnly),
			StartedAt: e.StartedAt.UTC(), Late: e.Late, OccurredAtUTC: e.StartedAt.UTC(),
		}, nil
	case attendance.Ended:
		ids, err := parseIDs(e.TenantID.String(), string(e.ID), e.Member)
		if err != nil {
			return nil, err
		}
		return DayEndedV1{
			TenantIDClaim: ids[0], DayID: ids[1], MembershipID: ids[2], BusinessDate: e.BusinessDate.Format(time.DateOnly),
			StartedAt: e.StartedAt.UTC(), EndedAt: e.EndedAt.UTC(), WorkedMinutes: e.WorkedMinutes, OccurredAtUTC: e.EndedAt.UTC(),
		}, nil
	case correction.Requested:
		ids, err := parseIDs(e.TenantID.String(), string(e.ID), e.Member)
		if err != nil {
			return nil, err
		}
		manager, err := optionalID(e.ManagerAtRequest)
		if err != nil {
			return nil, err
		}
		return AttendanceCorrectionRequestedV1{
			TenantIDClaim: ids[0], CorrectionID: ids[1], MembershipID: ids[2], BusinessDate: e.BusinessDate.Format(time.DateOnly),
			ManagerMembershipID: manager, OccurredAtUTC: e.At.UTC(),
		}, nil
	case correction.Decided:
		ids, err := parseIDs(e.TenantID.String(), string(e.ID), e.Member, e.DecidedBy)
		if err != nil {
			return nil, err
		}
		day := e.BusinessDate.Format(time.DateOnly)
		if e.State == correction.Approved {
			return AttendanceCorrectionApprovedV1{TenantIDClaim: ids[0], CorrectionID: ids[1], MembershipID: ids[2], BusinessDate: day, DecidedBy: ids[3], OccurredAtUTC: e.At.UTC()}, nil
		}
		return AttendanceCorrectionRejectedV1{TenantIDClaim: ids[0], CorrectionID: ids[1], MembershipID: ids[2], BusinessDate: day, DecidedBy: ids[3], OccurredAtUTC: e.At.UTC()}, nil
	default:
		panic(fmt.Sprintf("people integrationevents: unmapped domain event %T", d))
	}
}

func optionalID(raw string) (*uuid.UUID, error) {
	if raw == "" {
		return nil, nil //nolint:nilnil // absent is a value here
	}
	ids, err := parseIDs(raw)
	if err != nil {
		return nil, err
	}
	return &ids[0], nil
}

func parseIDs(raw ...string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, len(raw))
	for i, r := range raw {
		id, err := uuid.Parse(r)
		if err != nil {
			return nil, fmt.Errorf("people integrationevents: id: %w", err)
		}
		out[i] = id
	}
	return out, nil
}
