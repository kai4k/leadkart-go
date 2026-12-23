//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) CreateMemberAndLogin(t *testing.T, owner RegisteredTenant, prefix string) (string, string) {
	t.Helper()
	m := f.CreateMember(t, owner, prefix)
	return m.MembershipID, f.LoginToken(t, m.Email, m.Password)
}

// createdMember is a member the owner created over HTTP, with the
// credentials needed to log in again after its roles change. The name is kept
// because the fixture generates it: a test that asserts on a name compares it with
// these fields rather than with a literal it invented.
type CreatedMember struct {
	MembershipID, PersonID, Email, Password string
	FirstName, LastName                     string
}

// displayName is the name the member lists and search return.
func (m CreatedMember) DisplayName() string { return m.FirstName + " " + m.LastName }

func (f HTTPFixture) CreateMember(t *testing.T, owner RegisteredTenant, prefix string) CreatedMember {
	t.Helper()
	gen := f.Gen(t)
	email := gen.Email(prefix)
	password := gen.Password()
	// The first name carries the label (and the fixture token): the member picker
	// searches by name, so a test needs a substring it knows is there.
	first, last := gen.Label(prefix), gen.LastName()
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken,
		ports.CreateUserRequest{Email: email, Password: password, FirstName: first, LastName: last})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create member: %d %s", resp.Status, resp.Body)
	}
	var cu ports.CreateUserResponse
	if err := json.Unmarshal(resp.Body, &cu); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return CreatedMember{MembershipID: cu.MembershipID, PersonID: cu.PersonID, Email: email, Password: password,
		FirstName: first, LastName: last}
}

func (f HTTPFixture) LoginToken(t *testing.T, email, password string) string {
	t.Helper()
	identitytest.ClearMustChangePassword(t, f.Pool, email)
	resp := f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: email, Password: password, DeviceLabel: "http"})
	if resp.Status != http.StatusOK {
		t.Fatalf("login %s: %d %s", email, resp.Status, resp.Body)
	}
	var lr ports.LoginResponse
	if err := json.Unmarshal(resp.Body, &lr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return lr.AccessToken
}

func (f HTTPFixture) RoleIDByName(t *testing.T, token, name string) string {
	t.Helper()
	resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/roles", token, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("list roles: %d %s", resp.Status, resp.Body)
	}
	var lr ports.ListRolesResponse
	if err := json.Unmarshal(resp.Body, &lr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, r := range lr.Roles {
		if r.Name == name {
			return r.ID
		}
	}
	t.Fatalf("role %q not found", name)
	return ""
}

func (f HTTPFixture) GetUser(t *testing.T, token, id string) ports.UserDto {
	t.Helper()
	resp := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+id, token, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("get user %s: %d %s", id, resp.Status, resp.Body)
	}
	var u ports.UserDto
	if err := json.Unmarshal(resp.Body, &u); err != nil {
		t.Fatalf("decode user: %v", err)
	}
	return u
}
