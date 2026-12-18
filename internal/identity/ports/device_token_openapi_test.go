package ports_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The spec lists X-Device-Token on exactly the routes that read it (ADR 0079 amendment; review M6): the BFF
// builds its calls from the spec, and a route that reads the header without listing it never gets it.
func TestOpenAPI_TheDeviceTokenHeaderIsOnEveryRouteThatReadsIt(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatalf("read the spec: %v", err)
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Ref string `yaml:"$ref"`
			} `yaml:"parameters"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse the spec: %v", err)
	}
	// The routes whose handlers read the header (ports: deviceTokenOf, signedInSession).
	reads := []string{
		"POST /api/v1/auth/login",
		"POST /api/v1/auth/login/company",
		"POST /api/v1/auth/login/mfa",
		"POST /api/v1/auth/login/mfa/enrolment/confirmation",
		"POST /api/v1/auth/step-up",
		"POST /api/v1/auth/me/mfa/enrolment",
		"POST /api/v1/auth/me/mfa/enrolment/confirmation",
		"POST /api/v1/auth/me/mfa/recovery-codes",
	}
	var listed []string
	for path, ops := range spec.Paths {
		for method, op := range ops {
			for _, p := range op.Parameters {
				if p.Ref == "#/components/parameters/XDeviceToken" {
					listed = append(listed, strings.ToUpper(method)+" "+path)
				}
			}
		}
	}
	slices.Sort(listed)
	slices.Sort(reads)
	if !slices.Equal(listed, reads) {
		t.Fatalf("X-Device-Token is listed on\n  %q\nbut read by\n  %q", listed, reads)
	}
}
