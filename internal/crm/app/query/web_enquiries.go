package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
	"github.com/leadkart/leadkart-go/internal/crm/domain/webenquiry"
)

// WebFormReader finds the company behind a public form's key.
type WebFormReader interface {
	GetTenantByWebFormKey(ctx context.Context, key string) (tenancy.ID, error)
	GetByTenant(ctx context.Context, tenantID tenancy.ID) (*leadsettings.Settings, error)
}

// GetWebFormHandler is what the public form shows: its heading and nothing else of the company.
type GetWebFormHandler struct{ forms WebFormReader }

// NewGetWebFormHandler wires the handler.
func NewGetWebFormHandler(forms WebFormReader) GetWebFormHandler {
	if forms == nil {
		panic("query: NewGetWebFormHandler forms required")
	}
	return GetWebFormHandler{forms: forms}
}

// Handle answers the heading; an unknown or retired key is leadsettings.ErrNotFound.
func (h GetWebFormHandler) Handle(ctx context.Context, key string) (string, error) {
	tid, err := h.forms.GetTenantByWebFormKey(ctx, key)
	if err != nil {
		return "", fmt.Errorf("get web form: %w", err)
	}
	s, err := h.forms.GetByTenant(ctx, tid)
	if err != nil {
		return "", fmt.Errorf("get web form: %w", err)
	}
	return s.WebFormTitle(), nil
}

// WebEnquiryView is one enquiry as staff read it.
type WebEnquiryView struct {
	ID           string
	LeadID       string
	Name         string
	Phone        string
	City         string
	Pincode      string
	Message      string
	ExistingLead bool
	ReceivedAt   time.Time
}

// WebEnquiryLister pages a company's enquiries.
type WebEnquiryLister interface {
	ListPage(ctx context.Context, tenantID tenancy.ID, cursor pagination.Cursor, pageSize int) (pagination.Page[*webenquiry.Enquiry], error)
}

// ListWebEnquiriesHandler reads a company's enquiries, newest first.
type ListWebEnquiriesHandler struct{ enquiries WebEnquiryLister }

// NewListWebEnquiriesHandler wires the handler.
func NewListWebEnquiriesHandler(enquiries WebEnquiryLister) ListWebEnquiriesHandler {
	if enquiries == nil {
		panic("query: NewListWebEnquiriesHandler enquiries required")
	}
	return ListWebEnquiriesHandler{enquiries: enquiries}
}

// ListWebEnquiriesQuery asks for one page of a company's enquiries.
type ListWebEnquiriesQuery struct {
	TenantID tenancy.ID
	Cursor   pagination.Cursor
	PageSize int
}

// Handle answers one page.
func (h ListWebEnquiriesHandler) Handle(ctx context.Context, q ListWebEnquiriesQuery) (pagination.Page[WebEnquiryView], error) {
	page, err := h.enquiries.ListPage(ctx, q.TenantID, q.Cursor, q.PageSize)
	if err != nil {
		return pagination.Page[WebEnquiryView]{}, fmt.Errorf("list web enquiries: %w", err)
	}
	items := make([]WebEnquiryView, len(page.Items))
	for i, e := range page.Items {
		s := e.Submission()
		items[i] = WebEnquiryView{ID: string(e.ID()), LeadID: string(e.LeadID()), Name: s.Name, Phone: s.Phone, City: s.City, Pincode: s.Pincode, Message: s.Message, ExistingLead: e.ExistingLead(), ReceivedAt: e.ReceivedAt()}
	}
	return pagination.Page[WebEnquiryView]{Items: items, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}
