//go:build integration

// Component tests of the Documents module (ADR 0062): the real routes and subscribers over the real
// schema and templates, every neighbour and outside system a fake, one journey each.
//
// SQL-CONTRACT COVERAGE for this file (ADR 0062): none of its own — the SQL is proven in adapters/.
//
// arch-test:no-timeout-needed — per-test database clone + package-level `-timeout` bound execution.
package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"go.uber.org/goleak"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/tokenclaims"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/app/sources"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/ports"
	"github.com/leadkart/leadkart-go/internal/documents/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/documents/service"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

var sharedPG *pgtest.Container

func TestMain(m *testing.M) {
	code := pgtest.RunMain(m, pgtest.Config{}, func(c *pgtest.Container) { sharedPG = c })
	if code == 0 {
		if err := goleak.Find(pgtest.GoleakOptions()...); err != nil {
			fmt.Fprintf(os.Stderr, "goleak: %v\n", err)
			code = 1
		}
	}
	os.Exit(code)
}

type fakeTokens map[string]*tokenclaims.Claims

func (f fakeTokens) Verify(token string) (*tokenclaims.Claims, error) {
	if c, ok := f[token]; ok {
		return c, nil
	}
	return nil, errors.New("unknown token")
}

type freshStamps struct{}

func (freshStamps) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// objects is the object store.
type objects struct {
	mu   sync.Mutex
	kept map[string][]byte
}

func (o *objects) Put(_ context.Context, key string, b []byte, _ string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.kept[key] = b
	return nil
}

func (o *objects) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	b, ok := o.kept[key]
	if !ok {
		return nil, 0, errors.New("no object " + key)
	}
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}

func (*objects) CheckRetention(context.Context, int) error { return nil }

// printer is the PDF renderer; down makes it unreachable.
type printer struct{ down bool }

func (p *printer) Convert(context.Context, printdoc.Page) ([]byte, error) {
	if p.down {
		return nil, printdoc.ErrRendererUnavailable
	}
	return []byte("%PDF-fake"), nil
}

func (p *printer) Merge(_ context.Context, pdfs [][]byte) ([]byte, error) {
	if p.down {
		return nil, printdoc.ErrRendererUnavailable
	}
	return bytes.Join(pdfs, nil), nil
}

const memberName = "Asha Rao"

// fakeNeighbours answers for Identity, Company Settings, Orders and Purchase.
type fakeNeighbours struct{}

func (fakeNeighbours) MemberNames(_ context.Context, _ tenancy.ID, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		out[id] = memberName
	}
	return out, nil
}

func (fakeNeighbours) Subtree(_ context.Context, _ tenancy.ID, id string) ([]hierarchy.Node, error) {
	return []hierarchy.Node{{ID: id}}, nil
}

func (fakeNeighbours) CopyLabels(context.Context, tenancy.ID, kind.Slug) ([]string, error) {
	return nil, nil
}

func (fakeNeighbours) CompanyProfile(context.Context, tenancy.ID) (query.CompanyFacts, error) {
	return query.CompanyFacts{LegalName: "Doc Pharma Pvt Ltd"}, nil
}

func (fakeNeighbours) ValidLicences(context.Context, tenancy.ID, time.Time) ([]query.LicenceFacts, error) {
	return nil, nil
}

func (fakeNeighbours) PrintSettings(context.Context, tenancy.ID) (query.PrintFacts, error) {
	return query.PrintFacts{}, nil
}

func (fakeNeighbours) PurchaseOrder(context.Context, tenancy.ID, string) (query.PurchaseOrderFacts, error) {
	return query.PurchaseOrderFacts{Number: "PO/1", Date: time.Now(), Version: 1}, nil
}

func (fakeNeighbours) Invoice(context.Context, query.SalesQuery) (query.InvoiceFacts, error) {
	return query.InvoiceFacts{Number: "INV/1", Date: time.Now()}, nil
}

func (fakeNeighbours) CreditNote(context.Context, query.SalesQuery) (query.CreditNoteFacts, error) {
	return query.CreditNoteFacts{}, printdoc.ErrSourceNotFound
}

func (fakeNeighbours) Receipt(context.Context, query.SalesQuery) (query.ReceiptFacts, error) {
	return query.ReceiptFacts{}, printdoc.ErrSourceNotFound
}

func (fakeNeighbours) PackingSlip(context.Context, query.SalesQuery) (query.PackingSlipFacts, error) {
	return query.PackingSlipFacts{}, printdoc.ErrSourceNotFound
}

type component struct {
	url      string
	tenantID uuid.UUID
	// owner is an administrator of the company; stranger of another company.
	owner, stranger string
	printer         *printer
	invoiceIssued   func(t *testing.T, invoiceID string)
}

func newComponent(t *testing.T) component {
	t.Helper()
	pool := sharedPG.Pool(t)
	tx := pg.NewTransactor(pool)
	f := fakeNeighbours{}
	store := &objects{kept: map[string][]byte{}}
	p := &printer{}
	letterheads := sources.NewLetterheads(f, query.NewFileContentHandler(adapters.NewFileRepository(tx), store))
	a, err := service.NewApplication(tx, time.Now, service.Neighbours{
		Store: store, Renderer: p, Names: f, Letterheads: letterheads, Labels: f, LeadTeam: f,
		Loaders: printdoc.Loaders{
			kind.PurchaseOrder: sources.PurchaseOrder{Orders: f, Letterheads: letterheads},
			kind.Invoice: sources.Invoice{Sales: f, Letterheads: letterheads, QR: func(string, string, int64, string) ([]byte, error) {
				return nil, nil
			}},
		},
	})
	if err != nil {
		t.Fatalf("application: %v", err)
	}

	// The company itself is Identity's; files and renditions hang off it.
	tenantID := ids.NewV7()
	s, err := slug.New("doc-" + tenantID.String()[24:])
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	addr, err := email.New("admin@doc.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	company, err := tenant.New(tenancy.ID(tenantID.String()), s, "Doc Pharma Pvt Ltd", "Doc", addr, time.Now())
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	if err := identityadapters.NewTenantRepository(pool, tx).Add(t.Context(), company); err != nil {
		t.Fatalf("add tenant: %v", err)
	}

	perms := permission.IdentityPermissions
	rank := permission.AdminTierRank
	claims := func(tenantID string) *tokenclaims.Claims {
		return &tokenclaims.Claims{
			RegisteredClaims: jwtv5.RegisteredClaims{Subject: ids.NewV7().String()},
			TenantID:         tenantID, TenantSlug: s.String(), MembershipID: ids.NewV7().String(), Rank: &rank,
			Permissions: []string{
				perms.CompanySettings.Read, perms.CompanySettings.Manage, perms.Orders.Invoices.Read, perms.Orders.Orders.ReadAll,
				kind.Registered()[kind.PurchaseOrder].ReadPermission,
			},
			SecurityStamp: "stamp", FamilyID: ids.NewV7().String(),
		}
	}
	c := component{tenantID: tenantID, owner: "owner", stranger: "stranger", printer: p}
	mux := http.NewServeMux()
	log := slog.New(slog.DiscardHandler)
	ports.AddRoutes(mux, log, a, fakeTokens{
		c.owner:    claims(tenantID.String()),
		c.stranger: claims(ids.NewV7().String()),
	}, freshStamps{})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c.url = srv.URL

	c.invoiceIssued = func(t *testing.T, invoiceID string) {
		t.Helper()
		for _, h := range service.NewEventHandlers(a, log) {
			if h.HandlerName() != subscribers.HandlerPrerenderInvoice {
				continue
			}
			event := &ordersevents.InvoiceIssuedV1{TenantIDClaim: tenantID, InvoiceID: invoiceID}
			if err := h.Handle(tenancy.WithID(t.Context(), tenancy.ID(tenantID.String())), event); err != nil {
				t.Fatalf("prerender: %v", err)
			}
			return
		}
		t.Fatal("no prerender handler")
	}
	return c
}

// call sends one request as token ("" for the public) and wants status.
func (c component) call(t *testing.T, token, method, path, contentType string, body io.Reader, want int) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, c.url+path, body)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s: status %d want %d: %s", method, path, resp.StatusCode, want, raw)
	}
	return raw
}

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return out
}

func TestComponent_AnUploadedLogoIsReadBackByItsCompanyOnly(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	var picture, form bytes.Buffer
	if err := png.Encode(&picture, image.NewNRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatalf("png: %v", err)
	}
	w := multipart.NewWriter(&form)
	if err := w.WriteField("purpose", "letterhead_logo"); err != nil {
		t.Fatalf("form: %v", err)
	}
	part, err := w.CreateFormFile("file", "logo.png")
	if err != nil {
		t.Fatalf("form: %v", err)
	}
	if _, err := part.Write(picture.Bytes()); err != nil {
		t.Fatalf("form: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("form: %v", err)
	}
	id := decode[ports.CreatedDto](t, c.call(t, c.owner, http.MethodPost, "/api/v1/files", w.FormDataContentType(), &form, http.StatusCreated)).ID

	c.call(t, c.owner, http.MethodGet, "/api/v1/files/"+id, "", nil, http.StatusOK)
	content := c.call(t, c.owner, http.MethodGet, "/api/v1/files/"+id+"/contents", "", nil, http.StatusOK)
	if _, err := png.Decode(bytes.NewReader(content)); err != nil {
		t.Fatalf("content is not a PNG: %v", err)
	}
	c.call(t, c.stranger, http.MethodGet, "/api/v1/files/"+id, "", nil, http.StatusNotFound)
	c.call(t, c.stranger, http.MethodGet, "/api/v1/files/"+id+"/contents", "", nil, http.StatusNotFound)
}

func TestComponent_ASharedPurchaseOrderOpensUntilItsLinkIsRevoked(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	links := "/api/v1/documents/" + string(kind.PurchaseOrder) + "/" + uuid.NewString() + "/share-links"

	created := decode[ports.CreatedShareLinkDto](t, c.call(t, c.owner, http.MethodPost, links, "application/json", strings.NewReader(`{}`), http.StatusCreated))
	public := "/api/v1/shared-documents/" + created.Token
	if got := c.call(t, "", http.MethodGet, public, "", nil, http.StatusOK); string(got) != "%PDF-fake" {
		t.Fatalf("shared document = %q", got)
	}

	c.call(t, c.owner, http.MethodPost, links+"/"+created.ID+"/revocations", "application/json",
		strings.NewReader(`{"reason":"wrong party"}`), http.StatusOK)
	// A revoked link answers as not found.
	gone := c.call(t, "", http.MethodGet, public, "", nil, http.StatusNotFound)
	if !bytes.Contains(gone, []byte("shared_document_not_found")) {
		t.Fatalf("revoked link answers %s", gone)
	}
	list := decode[ports.ShareLinkListDto](t, c.call(t, c.owner, http.MethodGet, links, "", nil, http.StatusOK))
	if len(list.Items) != 1 || list.Items[0].RevokedAt == nil || list.Items[0].CreatedByName != memberName {
		t.Fatalf("links = %+v, want the one revoked link naming its creator", list.Items)
	}
}

func TestComponent_AnIssuedInvoiceIsServedFromItsArchiveWhileTheRendererIsDown(t *testing.T) {
	t.Parallel()
	c := newComponent(t)
	invoiceID := uuid.NewString()

	c.invoiceIssued(t, invoiceID)
	c.printer.down = true

	got := c.call(t, c.owner, http.MethodGet, "/api/v1/documents/"+string(kind.Invoice)+"/"+invoiceID, "", nil, http.StatusOK)
	if string(got) != "%PDF-fake" {
		t.Fatalf("archived invoice = %q", got)
	}
}
