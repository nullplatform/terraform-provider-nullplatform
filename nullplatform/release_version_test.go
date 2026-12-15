package nullplatform

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"text/template"
)

// releaseLdflags are the linker flags .goreleaser.yml passes, with version in
// place of the release's.
func releaseLdflags(t *testing.T, version string) string {
	t.Helper()
	config, err := os.ReadFile("../.goreleaser.yml")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^ +ldflags:\n +- '(.+)'$`).FindSubmatch(config)
	if match == nil {
		t.Fatal("no ldflags found in .goreleaser.yml")
	}
	flags, err := template.New("ldflags").Option("missingkey=error").Parse(string(match[1]))
	if err != nil {
		t.Fatal(err)
	}
	var rendered strings.Builder
	if err := flags.Execute(&rendered, map[string]string{"Version": version, "Commit": "none"}); err != nil {
		t.Fatal(err)
	}
	return rendered.String()
}

// A released binary gives the API its version. The linker ignores a -X flag
// whose variable does not exist, so nothing else fails when .goreleaser.yml and
// main.go stop agreeing: the release just says "dev".
//
// The binary is built with the release's linker flags and run by a real
// terraform. It does not trust a test server's certificate, so the header is read from its
// request log, which it writes before it connects to a port nothing listens on.
func TestReleasedBinary_UserAgentCarriesTheVersion(t *testing.T) {
	dir := t.TempDir()
	build := exec.Command("go", "build", "-ldflags", releaseLdflags(t, "9.8.7"), "-o", filepath.Join(dir, "terraform-provider-nullplatform"), "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	for name, content := range map[string]string{
		"terraform.tfrc": fmt.Sprintf(`provider_installation {
  dev_overrides { "nullplatform/nullplatform" = %q }
  direct {}
}`, dir),
		"main.tf": `terraform {
  required_providers {
    nullplatform = { source = "nullplatform/nullplatform" }
  }
}
provider "nullplatform" {
  host    = "127.0.0.1:1"
  api_key = "test-key"
}
data "nullplatform_account" "any" {
  id = 1
}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	plan := exec.Command("terraform", "plan", "-input=false", "-no-color")
	plan.Dir = dir
	// Without the caller's own TF_ variables: one can hide the log, or make
	// terraform use another provider than the one just built.
	env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "TF_") })
	plan.Env = append(env, "TF_CLI_CONFIG_FILE="+filepath.Join(dir, "terraform.tfrc"), "TF_LOG=info", "CHECKPOINT_DISABLE=1")
	// The plan fails, nothing answers it; what counts is what it tried to send.
	out, err := plan.CombinedOutput()
	sent := regexp.MustCompile(`User-Agent: \S+`).FindAllString(string(out), -1)
	if len(sent) == 0 {
		t.Fatalf("the provider logged no request (terraform plan: %v):\n%s", err, out)
	}
	for _, got := range sent {
		if want := "User-Agent: terraform-provider-nullplatform/9.8.7"; got != want {
			t.Errorf("the released binary sent %q, want %q", got, want)
		}
	}
}
