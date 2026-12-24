package integrationevents

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/exports/domain/exportrequest"
)

var errUnknownEvent = errors.New("exports integrationevents: unknown domain event")

// FromDomainEvent translates an Exports domain event into its wire record.
func FromDomainEvent(d exportrequest.Event) (Event, error) {
	switch e := d.(type) {
	case exportrequest.RequestedEvent:
		tenantID, exportID, err := parsePair(e.TenantID.String(), e.ExportID.String())
		if err != nil {
			return nil, err
		}
		return ExportRequestedV1{TenantIDClaim: tenantID, ExportID: exportID, OccurredAtUTC: e.At.UTC()}, nil
	case exportrequest.ReadyEvent:
		tenantID, exportID, err := parsePair(e.TenantID.String(), e.ExportID.String())
		if err != nil {
			return nil, err
		}
		memberID, err := uuid.Parse(e.MembershipID)
		if err != nil {
			return nil, fmt.Errorf("exports integrationevents: membership_id: %w", err)
		}
		return ExportReadyV1{
			TenantIDClaim: tenantID, ExportID: exportID, MembershipID: memberID, Name: e.Name,
			Format: e.Format, FileName: e.FileName, RowCount: e.Rows, ReadyAtUTC: e.At.UTC(),
		}, nil
	case exportrequest.FailedEvent:
		tenantID, exportID, err := parsePair(e.TenantID.String(), e.ExportID.String())
		if err != nil {
			return nil, err
		}
		memberID, err := uuid.Parse(e.MembershipID)
		if err != nil {
			return nil, fmt.Errorf("exports integrationevents: membership_id: %w", err)
		}
		return ExportFailedV1{
			TenantIDClaim: tenantID, ExportID: exportID, MembershipID: memberID, Name: e.Name,
			Format: e.Format, OccurredAtUTC: e.At.UTC(),
		}, nil
	}
	return nil, fmt.Errorf("%w: %T", errUnknownEvent, d)
}

func parsePair(tenant, export string) (tenantID, exportID uuid.UUID, err error) {
	if tenantID, err = uuid.Parse(tenant); err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("exports integrationevents: tenant_id: %w", err)
	}
	if exportID, err = uuid.Parse(export); err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("exports integrationevents: export_id: %w", err)
	}
	return tenantID, exportID, nil
}
