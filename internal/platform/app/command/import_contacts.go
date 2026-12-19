package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/platform/domain/contactupload"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadform"
	"github.com/leadkart/leadkart-go/internal/platform/domain/unverifiedcontact"
)

// ImportContactRow is one row of a contact upload: the fields of the create body, as the browser sends them.
type ImportContactRow struct {
	ContactName    string   `json:"contact_name"`
	MobileE164     string   `json:"mobile_e164"`
	Email          string   `json:"email,omitzero"`
	Pincode        string   `json:"pincode"`
	City           string   `json:"city"`
	District       string   `json:"district"`
	State          string   `json:"state"`
	Street         string   `json:"street,omitzero"`
	HasDrugLicence bool     `json:"has_drug_licence"`
	HasGst         bool     `json:"has_gst"`
	GstNumber      string   `json:"gst_number,omitzero"`
	HasPan         bool     `json:"has_pan"`
	PanNumber      string   `json:"pan_number,omitzero"`
	BusinessType   string   `json:"business_type"`
	MedicineSystem string   `json:"medicine_system"`
	ProductRanges  []string `json:"product_ranges"`
	DosageForms    []string `json:"dosage_forms"`
	OrderValue     string   `json:"order_value"`
	BuyTimeline    string   `json:"buy_timeline"`
}

// The row codes the upload adds to bulkimport's.
const (
	// ImportCodeContactDuplicate: a live contact or a lead already holds the mobile.
	ImportCodeContactDuplicate = "contact_duplicate"
	// ImportCodeDoNotContact: the mobile carries the do-not-contact mark.
	ImportCodeDoNotContact = "do_not_contact"
	// ImportCodeInvalidLeadForm: the row breaks a lead-form rule that names no field of its own.
	ImportCodeInvalidLeadForm = "invalid_lead_form"
)

const (
	importFieldMobile = "mobile_e164"
	importFieldRow    = "row"
)

// ImportContactsCommand is one chunk of a contact upload; By is the staff member who uploads it.
type ImportContactsCommand struct {
	By      unverifiedcontact.MembershipID
	Request bulkimport.Request[ImportContactRow]
	// CommandID is the request's X-Command-Id; a commit requires one (bulkimport.ErrCommandIDRequired).
	CommandID uuid.UUID
}

// ImportContactsResult is the verdict of every row of the chunk, in row order (with the new contacts' ids on a commit).
type ImportContactsResult struct {
	Results []bulkimport.RowResult
}

// ImportContactsHandler imports one chunk of raw contacts (marketplace D15; the strict kind of the bulk contract). Every row is
// judged by the rules of one contact staff create: the lead form, then the mobile (not repeated in the file, not held by a live
// contact or a lead, not marked do-not-contact: the same claim a create makes, under the number's lock). A dry run answers the
// verdicts and writes nothing. A commit is all or nothing: every row passes and the chunk's contacts (state new, carrying the
// upload's id) and the upload's log line commit together, or nothing is written. Bulk uploads arrive unverified (D15): only the
// approval of the upload verifies them.
type ImportContactsHandler struct {
	uow          pg.UnitOfWork
	contacts     unverifiedcontact.Repository
	uploads      contactupload.Repository
	mobiles      unverifiedcontact.MobileClaimer
	now          func() time.Time
	newContactID func() unverifiedcontact.ID
}

// NewImportContactsHandler wires the handler; every dependency is required.
func NewImportContactsHandler(
	uow pg.UnitOfWork, contacts unverifiedcontact.Repository, uploads contactupload.Repository, mobiles unverifiedcontact.MobileClaimer,
	now func() time.Time, newContactID func() unverifiedcontact.ID,
) ImportContactsHandler {
	if uow == nil || contacts == nil || uploads == nil || mobiles == nil || now == nil || newContactID == nil {
		panic("command: NewImportContactsHandler all dependencies required")
	}
	return ImportContactsHandler{uow: uow, contacts: contacts, uploads: uploads, mobiles: mobiles, now: now, newContactID: newContactID}
}

// Handle judges the chunk and, on a commit whose every row passes, writes it. A commit without a command id is
// bulkimport.ErrCommandIDRequired, before anything is read; a commit with a failing row is a *bulkimport.RefusedError.
func (h ImportContactsHandler) Handle(ctx context.Context, cmd ImportContactsCommand) (ImportContactsResult, error) {
	if !cmd.Request.DryRun && cmd.CommandID == uuid.Nil {
		return ImportContactsResult{}, fmt.Errorf("import contacts: %w", bulkimport.ErrCommandIDRequired)
	}
	rows := cmd.Request.Rows
	v := bulkimport.NewVerdicts(len(rows))
	forms := h.judgeForms(rows, v)
	now := h.now()
	err := h.uow.WithinTx(ctx, pg.TxScopePlatform, func(ctx context.Context) error {
		if err := h.judgeMobiles(ctx, forms, v); err != nil {
			return err
		}
		if cmd.Request.DryRun || !v.OK() {
			return nil
		}
		return h.write(ctx, cmd, forms, v, now)
	})
	switch {
	case err != nil:
		return ImportContactsResult{}, fmt.Errorf("import contacts: %w", err)
	case !cmd.Request.DryRun && !v.OK():
		return ImportContactsResult{}, &bulkimport.RefusedError{Results: v.Results()}
	}
	return ImportContactsResult{Results: v.Results()}, nil
}

// judgeForms builds each row's lead form and fails the rows whose form or whose mobile (repeated in the file) is refused. A row
// without a form is left nil.
func (h ImportContactsHandler) judgeForms(rows []ImportContactRow, v *bulkimport.Verdicts) []*leadform.Form {
	forms := make([]*leadform.Form, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for i, r := range rows {
		f, err := leadform.New(leadform.Input{
			ContactName: r.ContactName, MobileE164: r.MobileE164, Email: r.Email, Pincode: r.Pincode, City: r.City, District: r.District,
			State: r.State, Street: r.Street, HasDrugLicence: r.HasDrugLicence, HasGst: r.HasGst, GstNumber: r.GstNumber, HasPan: r.HasPan,
			PanNumber: r.PanNumber, BusinessType: leadform.BusinessType(r.BusinessType), MedicineSystem: leadform.MedicineSystem(r.MedicineSystem),
			ProductRanges: r.ProductRanges, DosageForms: r.DosageForms, OrderValue: leadform.OrderValue(r.OrderValue),
			BuyTimeline: leadform.BuyTimeline(r.BuyTimeline),
		})
		if err != nil {
			if fe, ok := fieldcheck.Of(err); ok {
				v.Fail(i, fe.Field, fe.Code)
			} else {
				v.Fail(i, importFieldRow, ImportCodeInvalidLeadForm)
			}
			continue
		}
		if _, dup := seen[f.MobileE164()]; dup {
			v.Fail(i, importFieldMobile, bulkimport.CodeDuplicateInImport)
			continue
		}
		seen[f.MobileE164()] = struct{}{}
		forms[i] = &f
	}
	return forms
}

// judgeMobiles claims each surviving row's number as a create does: a holder (a live contact or a lead) or the do-not-contact
// mark fails the row; any other error aborts the chunk.
func (h ImportContactsHandler) judgeMobiles(ctx context.Context, forms []*leadform.Form, v *bulkimport.Verdicts) error {
	for i, f := range forms {
		if f == nil {
			continue
		}
		holder, _, err := h.mobiles.Claim(ctx, f.MobileE164(), "")
		switch {
		case errors.Is(err, unverifiedcontact.ErrDoNotContact):
			v.Fail(i, importFieldMobile, ImportCodeDoNotContact)
		case err != nil:
			return fmt.Errorf("claim mobile: %w", err)
		case holder != nil:
			v.Fail(i, importFieldMobile, ImportCodeContactDuplicate)
		}
	}
	return nil
}

// write creates the chunk's contacts and extends the upload's log (it starts it with the import's first chunk).
func (h ImportContactsHandler) write(ctx context.Context, cmd ImportContactsCommand, forms []*leadform.Form, v *bulkimport.Verdicts, now time.Time) error {
	uploadID := cmd.Request.ImportID.String()
	n := len(forms)
	if err := h.recordChunk(ctx, cmd, uploadID, n, now); err != nil {
		return err
	}
	for i, f := range forms {
		c, err := unverifiedcontact.NewInUpload(h.newContactID(), *f, cmd.By, uploadID, now)
		if err != nil {
			return fmt.Errorf("row %d: %w", i, err)
		}
		if err := h.contacts.Add(ctx, c); err != nil {
			return fmt.Errorf("persist contact: %w", err)
		}
		v.Created(i, c.ID().String())
	}
	return nil
}

// recordChunk extends the upload's log with the chunk, starting it with the import's first chunk. It runs before the contacts, which carry the upload's id.
func (h ImportContactsHandler) recordChunk(ctx context.Context, cmd ImportContactsCommand, uploadID string, n int, now time.Time) error {
	err := h.uploads.UpdateByID(ctx, contactupload.ID(uploadID), func(u *contactupload.Upload) (bool, error) {
		if u.UploadedBy() != cmd.By {
			return false, contactupload.ErrNotUploader
		}
		return true, u.AddChunk(n, n)
	})
	if errors.Is(err, contactupload.ErrNotFound) {
		u, nerr := contactupload.New(contactupload.ID(uploadID), cmd.Request.FileName, cmd.By, now)
		if nerr != nil {
			return nerr
		}
		if nerr := u.AddChunk(n, n); nerr != nil {
			return nerr
		}
		return h.uploads.Add(ctx, u)
	}
	return err
}
