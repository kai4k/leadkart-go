package ports_test

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

// TestOpenAPI_MfaCodeFormats pins the one code field of the MFA routes (production lane Task 14,
// pre-flight F-N9): api/openapi.yaml states both formats Go tells apart, exactly as the domain
// matches them, and every MFA code request refers to it.
func TestOpenAPI_MfaCodeFormats(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatalf("read the spec: %v", err)
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				AnyOf      []struct{ Pattern string } `yaml:"anyOf"` //nolint:tagliatelle // OpenAPI names its keys
				Properties map[string]struct {
					Ref string `yaml:"$ref"`
				} `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse the spec: %v", err)
	}
	code, ok := spec.Components.Schemas["MfaCode"]
	if !ok || len(code.AnyOf) != 2 {
		t.Fatalf("MfaCode %+v, want two patterns", code)
	}
	if code.AnyOf[0].Pattern != mfa.TOTPCodePattern || code.AnyOf[1].Pattern != mfa.RecoveryCodePattern {
		t.Fatalf("MfaCode patterns %q and %q, want %q and %q", code.AnyOf[0].Pattern, code.AnyOf[1].Pattern, mfa.TOTPCodePattern, mfa.RecoveryCodePattern)
	}
	if ref := spec.Components.Schemas["MfaCodeRequest"].Properties["code"].Ref; ref != "#/components/schemas/MfaCode" {
		t.Fatalf("MfaCodeRequest.code refers to %q, want MfaCode", ref)
	}
}

// Round 2 item 7: the spec says what self-enrolment is (review sec2 I-1, I-2): a replacement for
// staff who hold a factor (anyone else mfa_not_offered), a step-up on the start and on the
// confirmation, the held factor live until the confirmation, and the secret never cached.
func TestOpenAPI_SelfEnrolmentIsAStaffReplacementBehindAStepUp(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatalf("read the spec: %v", err)
	}
	type answer struct {
		Description string               `yaml:"description"`
		Headers     map[string]yaml.Node `yaml:"headers"`
	}
	var spec struct {
		Paths map[string]struct {
			Post struct {
				Description string            `yaml:"description"`
				Responses   map[string]answer `yaml:"responses"`
			} `yaml:"post"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse the spec: %v", err)
	}
	start := spec.Paths["/api/v1/auth/me/mfa/enrolment"].Post
	confirm := spec.Paths["/api/v1/auth/me/mfa/enrolment/confirmation"].Post
	for _, want := range []struct{ what, text, in string }{
		{"start: staff only", "only to LeadKart staff", start.Description},
		{"start: a factor held", "who hold a confirmed factor", start.Description},
		{"start: the held factor stays live", "stays live", start.Description},
		{"start: a step-up", "step_up_required", start.Responses["403"].Description},
		{"start: anyone else", "mfa_not_offered", start.Responses["403"].Description},
		{"confirmation: a step-up", "step_up_required", confirm.Responses["403"].Description},
		{"confirmation: the held factor ends there", "factor and its recovery codes end", confirm.Description},
	} {
		if !strings.Contains(want.in, want.text) {
			t.Errorf("%s: the spec does not say %q", want.what, want.text)
		}
	}
	if _, ok := start.Responses["200"].Headers["Cache-Control"]; !ok {
		t.Error("start: the 200 carries a secret and declares no Cache-Control: no-store")
	}
}
