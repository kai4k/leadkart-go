package integrationevents

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/people/domain/leaveaccount"
	"github.com/leadkart/leadkart-go/internal/people/domain/leavetype"
)

func fromLeaveEvent(d any) (Event, error) {
	switch e := d.(type) {
	case leavetype.Changed:
		ids, err := parseIDs(e.TenantID.String(), string(e.ID))
		if err != nil {
			return nil, err
		}
		return LeaveTypeChangedV1{TenantIDClaim: ids[0], LeaveTypeID: ids[1], Change: string(e.Change), OccurredAtUTC: e.At.UTC()}, nil
	case leaveaccount.Requested:
		f, err := leaveFact(e.Fact)
		return LeaveRequestedV1{f}, err
	case leaveaccount.RequestApproved:
		f, err := leaveFact(e.Fact)
		return LeaveApprovedV1{f}, err
	case leaveaccount.RequestRejected:
		f, err := leaveFact(e.Fact)
		return LeaveRejectedV1{LeaveFact: f, Reason: e.Reason}, err
	case leaveaccount.RequestCancelled:
		f, err := leaveFact(e.Fact)
		return LeaveCancelledV1{LeaveFact: f, WasApproved: e.WasApproved, Reason: e.Reason}, err
	case leaveaccount.Adjusted:
		ids, err := parseIDs(e.TenantID.String(), e.Member, string(e.TypeID), e.By)
		if err != nil {
			return nil, err
		}
		return LeaveAdjustedV1{
			TenantIDClaim: ids[0], MembershipID: ids[1], LeaveTypeID: ids[2], Year: e.Year, HalfDays: e.HalfDays,
			Reason: e.Reason, ByMembershipID: ids[3], OccurredAtUTC: e.At.UTC(),
		}, nil
	case leaveaccount.Granted:
		ids, err := parseIDs(e.TenantID.String(), e.Member, string(e.TypeID))
		if err != nil {
			return nil, err
		}
		return LeaveGrantedV1{
			TenantIDClaim: ids[0], MembershipID: ids[1], LeaveTypeID: ids[2], Year: e.Year, Kind: string(e.Kind),
			HalfDays: e.HalfDays, OccurredAtUTC: e.At.UTC(),
		}, nil
	default:
		panic(fmt.Sprintf("people integrationevents: unmapped domain event %T", d))
	}
}

func leaveFact(f leaveaccount.Fact) (LeaveFact, error) {
	ids, err := parseIDs(f.TenantID.String(), string(f.ID), f.Member, string(f.TypeID))
	if err != nil {
		return LeaveFact{}, err
	}
	manager, err := optionalID(f.Manager)
	if err != nil {
		return LeaveFact{}, err
	}
	return LeaveFact{
		TenantIDClaim: ids[0], LeaveRequestID: ids[1], MembershipID: ids[2], LeaveTypeID: ids[3],
		FromDate: f.From.Format(time.DateOnly), ToDate: f.To.Format(time.DateOnly), HalfDays: f.HalfDays,
		ManagerMembershipID: manager, OccurredAtUTC: f.At.UTC(),
	}, nil
}
