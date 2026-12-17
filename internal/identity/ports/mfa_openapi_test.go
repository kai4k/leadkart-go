package ports_test

import (
	"os"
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
