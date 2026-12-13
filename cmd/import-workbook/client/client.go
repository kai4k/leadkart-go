// Package client is the importer's HTTP client of the Go API: it signs in from the environment
// (never from flags), lands one chunk on a kind's bulk route, waits out the company's import budget
// and mints a new session once when the old one expires. It never logs or answers a password or
// token.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// The sign-in modes.
const (
	// ModeOperator is a LeadKart operator importing through an impersonation session of the company.
	ModeOperator = "operator"
	// ModeAdmin is an admin of the company signing in to it.
	ModeAdmin = "admin"
)

// The environment variables the credentials come from.
const (
	EnvOperatorEmail    = "LEADKART_OPERATOR_EMAIL"
	EnvOperatorPassword = "LEADKART_OPERATOR_PASSWORD" //nolint:gosec // the variable's name, not a credential
	EnvAdminEmail       = "LEADKART_ADMIN_EMAIL"
	EnvAdminPassword    = "LEADKART_ADMIN_PASSWORD" //nolint:gosec // the variable's name, not a credential
)

// MinReasonRunes is the shortest impersonation reason Go accepts (trimmed).
const MinReasonRunes = 10

// ErrCompanyChoice is a sign-in whose password proves more than one company: the login answers a
// choice by company name, and the importer cannot tell which one is the --company slug.
var ErrCompanyChoice = errors.New("the password signs in to more than one company")

// Auth is who the importer signs in as.
type Auth struct {
	Mode            string // ModeOperator | ModeAdmin
	Email, Password string
	// Reason is the impersonation session's audit reason (operator mode).
	Reason string
}

// AuthFromEnv reads the credentials: LEADKART_OPERATOR_EMAIL and _PASSWORD (operator mode, which
// needs reason), else LEADKART_ADMIN_EMAIL and _PASSWORD.
func AuthFromEnv(getenv func(string) string, reason string) (Auth, error) {
	if e := getenv(EnvOperatorEmail); e != "" {
		p := getenv(EnvOperatorPassword)
		if p == "" {
			return Auth{}, fmt.Errorf("%s is set but %s is not", EnvOperatorEmail, EnvOperatorPassword)
		}
		r := strings.TrimSpace(reason)
		if len([]rune(r)) < MinReasonRunes {
			return Auth{}, fmt.Errorf("an operator import needs --reason of at least %d characters (the impersonation session's audit reason)", MinReasonRunes)
		}
		return Auth{Mode: ModeOperator, Email: e, Password: p, Reason: r}, nil
	}
	if e := getenv(EnvAdminEmail); e != "" {
		p := getenv(EnvAdminPassword)
		if p == "" {
			return Auth{}, fmt.Errorf("%s is set but %s is not", EnvAdminEmail, EnvAdminPassword)
		}
		return Auth{Mode: ModeAdmin, Email: e, Password: p}, nil
	}
	return Auth{}, fmt.Errorf("no credentials: set %s and %s (a LeadKart operator), or %s and %s (the company's admin)",
		EnvOperatorEmail, EnvOperatorPassword, EnvAdminEmail, EnvAdminPassword)
}

// emailVar is the variable the auth's email came from, to name in a refusal.
func (a Auth) emailVar() string {
	if a.Mode == ModeOperator {
		return EnvOperatorEmail
	}
	return EnvAdminEmail
}

// Request is one chunk of a sheet, as the bulk routes take it.
type Request struct {
	DryRun bool `json:"dry_run"`
	// ImportID is Go's, from the sheet's first dry run; "" on that first dry run.
	ImportID  string `json:"import_id,omitzero"`
	FileName  string `json:"file_name"`
	LastChunk bool   `json:"last_chunk"`
	// AssumeKeys (dry runs only) are the keys, per kind, the run takes as landed.
	AssumeKeys map[string][]string `json:"assume_keys,omitzero"`
	// AssumeTaken (dry runs and commits) are the values earlier chunks of the import took (their answers'
	// takes) that this chunk's rows take too, each with the source key of the row that took it first.
	AssumeTaken map[string]string   `json:"assume_taken,omitzero"`
	Rows        []map[string]string `json:"rows"`
}

// Landed is one row's outcome: the bulk routes' answer row (bulkimport.Landed).
type Landed = bulkimport.Landed

// Answer is a chunk's answer: the sheet's import and every row's outcome, in row order.
type Answer struct {
	ImportID string   `json:"import_id"`
	Results  []Landed `json:"results"`
}

// APIError is an answer of the API other than the one asked for: its status and RFC 9457 code.
type APIError struct {
	Method, Path string
	Status       int
	Code, Detail string
	Errors       map[string][]string
	// RetryAfter is the wait a 429 or 503 asks for (its Retry-After seconds); 0 when it names none.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.Status, e.Code)
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	if len(e.Errors) > 0 {
		b, _ := json.Marshal(e.Errors)
		s += " " + string(b)
	}
	return s
}

// maxWaits bounds how many times one chunk waits out a 429 or 503 before the importer gives up.
const maxWaits = 30

// MaxWait caps one wait: a Retry-After longer than this waits this long, then asks again.
const MaxWait = 60 * time.Second

// maxReplays bounds how many times a chunk is replayed after a network error (no answer at all),
// waiting 1, 2, then 4 seconds.
const maxReplays = 3

// sessionMinutes is an impersonation session's life; an import that outlives it mints a new one.
const sessionMinutes = 60

// Client lands chunks for one company. It signs in on its first call. Not safe for concurrent use:
// the importer lands one chunk at a time.
type Client struct {
	base    string
	auth    Auth
	company string
	hc      *http.Client
	sleep   func(context.Context, time.Duration) error

	token    string // the session's access token: never logged, never in an error
	tenantID string // the company's id (operator mode), looked up once
}

// New is a client of the API at baseURL that imports into company (its slug) as auth. sleep waits
// between attempts and stops early, answering ctx's error, when ctx ends ([Sleep]; a test records
// the waits).
func New(baseURL string, auth Auth, company string, hc *http.Client, sleep func(context.Context, time.Duration) error) *Client {
	return &Client{base: strings.TrimRight(baseURL, "/"), auth: auth, company: company, hc: hc, sleep: sleep}
}

// HTTPClient is the importer's HTTP client: each request bounded by timeout, and no redirect
// followed. A 307 or 308 would replay the sign-in body (the password) to wherever it points, plain
// http included, and a same-host redirect keeps the Bearer; the API never redirects, so a redirect
// answers as itself (an [*APIError]).
func HTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Sleep waits d, or until ctx ends (answering its error).
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Land sends one chunk of a workbook kind and answers Go's outcome of every row. One X-Command-Id
// names the chunk on every attempt, so a replay never lands it twice (Go answers the stored 200):
// a 429 (or 503) waits Retry-After, at most [MaxWait], and replays it; a network error (no answer)
// replays it up to 3 times, 1, 2 and 4 seconds apart; a 401 (an expired or stale session) mints a
// new session once and replays it.
func (c *Client) Land(ctx context.Context, kind string, req Request) (Answer, error) {
	path, ok := PathOf(kind)
	if !ok {
		return Answer{}, fmt.Errorf("no workbook route for kind %q", kind)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Answer{}, fmt.Errorf("encode the %s chunk: %w", kind, err)
	}
	if c.token == "" {
		if err := c.signIn(ctx); err != nil {
			return Answer{}, err
		}
	}
	commandID := uuid.NewString()
	var tries attempts
	for {
		var ans Answer
		err := c.do(ctx, http.MethodPost, path, c.token, commandID, body, http.StatusOK, &ans)
		if err == nil {
			if ans.Results == nil {
				ans.Results = []Landed{}
			}
			return ans, nil
		}
		if ctx.Err() != nil {
			return Answer{}, ctx.Err()
		}
		wait, remint, stop := tries.next(err)
		switch {
		case stop != nil:
			return Answer{}, stop
		case remint:
			if err := c.signIn(ctx); err != nil {
				return Answer{}, err
			}
		default:
			if err := c.sleep(ctx, wait); err != nil {
				return Answer{}, err
			}
		}
	}
}

// attempts counts a chunk's replays, so each kind of retry stays bounded.
type attempts struct {
	reminted       bool
	waits, replays int
}

// next decides what follows a failed attempt: a wait before the replay, a new session, or the
// error to stop with.
func (a *attempts) next(err error) (wait time.Duration, remint bool, stop error) {
	var (
		apiErr *APIError
		netErr *networkError
	)
	switch {
	case errors.As(err, &netErr) && a.replays < maxReplays:
		wait = time.Second << a.replays
		a.replays++
		return wait, false, nil
	case !errors.As(err, &apiErr):
		return 0, false, err
	case (apiErr.Status == http.StatusTooManyRequests || apiErr.Status == http.StatusServiceUnavailable) && a.waits < maxWaits:
		a.waits++
		return retryAfter(apiErr), false, nil
	case apiErr.Status == http.StatusUnauthorized && !a.reminted && apiErr.Code != "session_replaced":
		a.reminted = true
		return 0, true, nil
	}
	return 0, false, err
}

// retryAfter is the wait a 429 or 503 asks for: its Retry-After, else one second, at most [MaxWait].
func retryAfter(e *APIError) time.Duration {
	if e.RetryAfter > 0 {
		return min(e.RetryAfter, MaxWait)
	}
	return time.Second
}

// networkError is a request that got no answer (a dropped connection, a timeout).
type networkError struct{ err error }

func (e *networkError) Error() string { return e.err.Error() }
func (e *networkError) Unwrap() error { return e.err }

// ActiveGSTRates answers the rate (basis points) of each of the company's active GST rates and the
// company policy version they were read at (0: the company's settings are not seeded yet), read in the
// session the chunks are sent with, for the run's check of the GST % the products use.
func (c *Client) ActiveGSTRates(ctx context.Context) ([]int, int64, error) {
	if c.token == "" {
		if err := c.signIn(ctx); err != nil {
			return nil, 0, err
		}
	}
	var list struct {
		PolicyVersion int64 `json:"policy_version"`
		Items         []struct {
			RateBps int `json:"rate_bps"`
		} `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/company/gst-rates?active=true", c.token, "", nil, http.StatusOK, &list); err != nil {
		return nil, 0, err
	}
	rates := make([]int, 0, len(list.Items))
	for _, it := range list.Items {
		rates = append(rates, it.RateBps)
	}
	return rates, list.PolicyVersion, nil
}

// signIn opens the session the chunks are sent with: the login, then for an operator an
// impersonation session of the company, for an admin a check that the login is the company's.
func (c *Client) signIn(ctx context.Context) error {
	token, err := c.login(ctx)
	if err != nil {
		return err
	}
	if c.auth.Mode == ModeAdmin {
		var caps struct {
			TenantSlug string `json:"tenant_slug"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v1/auth/me/capabilities", token, "", nil, http.StatusOK, &caps); err != nil {
			return err
		}
		if !strings.EqualFold(caps.TenantSlug, c.company) {
			return fmt.Errorf("%s signs in to company %q, not %q", c.auth.emailVar(), caps.TenantSlug, c.company)
		}
		c.token = token
		return nil
	}
	if c.tenantID == "" {
		if c.tenantID, err = c.lookUp(ctx, token); err != nil {
			return err
		}
	}
	var session struct {
		AccessToken string `json:"access_token"`
	}
	in := map[string]any{"target_tenant_id": c.tenantID, "reason": c.auth.Reason, "duration_minutes": sessionMinutes}
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("encode the impersonation session: %w", err)
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/platform/impersonation/sessions", token, uuid.NewString(), body, http.StatusCreated, &session); err != nil {
		return err
	}
	c.token = session.AccessToken
	return nil
}

// lookUp is the id of the company slug names (ADR 0052's lookup).
func (c *Client) lookUp(ctx context.Context, token string) (string, error) {
	var found struct {
		Tenants []struct {
			ID string `json:"id"`
		} `json:"tenants"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/tenants?slug="+url.QueryEscape(c.company), token, "", nil, http.StatusOK, &found); err != nil {
		return "", err
	}
	if len(found.Tenants) == 0 {
		return "", fmt.Errorf("no company %q (or %s may not read it)", c.company, c.auth.emailVar())
	}
	return found.Tenants[0].ID, nil
}

// login signs the person in and answers the access token. A password that proves several
// companies answers a choice by name only, which the slug cannot settle: [ErrCompanyChoice].
func (c *Client) login(ctx context.Context) (string, error) {
	body, err := json.Marshal(map[string]string{"email": c.auth.Email, "password": c.auth.Password, "device_label": "leadkart-import"})
	if err != nil {
		return "", fmt.Errorf("encode the sign-in: %w", err)
	}
	var out struct {
		AccessToken        string `json:"access_token"`
		MustChangePassword bool   `json:"must_change_password"`
	}
	choice := &companyChoice{}
	err = c.do(ctx, http.MethodPost, "/api/v1/auth/login", "", "", body, http.StatusOK, &out, choice)
	var apiErr *APIError
	switch {
	case err == nil && out.MustChangePassword:
		return "", fmt.Errorf("%s holds a temporary password: sign in on the web and change it first", c.auth.emailVar())
	case err == nil:
		return out.AccessToken, nil
	case errors.As(err, &apiErr) && apiErr.Code == "company_choice_required":
		return "", fmt.Errorf("%w (%s): sign-in names a company by its name only, so it cannot pick %q; give that company's login a password of its own, or import as a LeadKart operator: %w",
			ErrCompanyChoice, strings.Join(choice.names(), ", "), c.company, err)
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized:
		return "", fmt.Errorf("sign-in of %s refused: check it and its password: %w", c.auth.emailVar(), err)
	default:
		return "", fmt.Errorf("sign-in of %s: %w", c.auth.emailVar(), err)
	}
}

// companyChoice is the companies of a 403 company_choice_required (its token is never read).
type companyChoice struct {
	Companies []struct {
		CompanyName string `json:"company_name"`
	} `json:"companies"`
}

func (cc *companyChoice) names() []string {
	out := make([]string, 0, len(cc.Companies))
	for _, c := range cc.Companies {
		out = append(out, c.CompanyName)
	}
	return out
}

// problem is the RFC 9457 body of an error answer.
type problem struct {
	Code   string              `json:"error"`
	Detail string              `json:"detail"`
	Errors map[string][]string `json:"errors"`
}

// do sends one request (token as the Bearer, commandID as X-Command-Id when set) and decodes a
// want answer into out; any other answer is an [*APIError], its body also decoded into each of
// alsoOnError.
func (c *Client) do(ctx context.Context, method, path, token, commandID string, body []byte, want int, out any, alsoOnError ...any) error {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, pathOnly(path), err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if commandID != "" {
		req.Header.Set("X-Command-Id", commandID)
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return &networkError{fmt.Errorf("%s %s: %w", method, pathOnly(path), err)}
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return &networkError{fmt.Errorf("%s %s: read the answer: %w", method, pathOnly(path), err)}
	}
	if res.StatusCode == want {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%s %s: decode the answer: %w", method, pathOnly(path), err)
		}
		return nil
	}
	var p problem
	_ = json.Unmarshal(raw, &p)
	for _, o := range alsoOnError {
		_ = json.Unmarshal(raw, o)
	}
	e := &APIError{Method: method, Path: pathOnly(path), Status: res.StatusCode, Code: p.Code, Detail: p.Detail, Errors: p.Errors}
	if n, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && n > 0 {
		e.RetryAfter = time.Duration(n) * time.Second
	}
	return e
}

// pathOnly is path without its query.
func pathOnly(path string) string {
	p, _, _ := strings.Cut(path, "?")
	return p
}
