// Without a name, Compose calls a stack after its folder, so the app showed up
// as "docker" with docker-api images and docker_* volumes.
package architecture_test

import (
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// arch-test:no-negative-fixture (RED proof: the test failed on compose.yml and compose.prod.yml, which had no name)
func TestArch_ComposeProjectsAreNamed(t *testing.T) {
	root := repoRoot(t)
	for file, want := range map[string]string{
		"compose.yml":        "leadkart",
		"compose.prod.yml":   "leadkart",
		"compose.testdb.yml": "leadkart-testdb",
	} {
		var doc struct {
			Name string `yaml:"name"`
		}
		if err := yaml.Unmarshal([]byte(mustReadFile(t, filepath.Join(root, "docker", file))), &doc); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		if doc.Name != want {
			t.Errorf("docker/%s: project name = %q, want %q", file, doc.Name, want)
		}
	}
}
