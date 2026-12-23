package nullplatform

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/nullplatform/terraform-provider-nullplatform/internal/fakeplatform"
)

const (
	flagsInstallation  = "nullplatform_package_installation.flags"
	flagsConfiguration = "nullplatform_package_configuration.production"
)

// runFake is a package with three versions: 0.1.0 (rev-1), which keeps no
// manifest, and 0.2.0 (rev-2, the default) and 0.3.0 (rev-3), which keep one
// that brings a hook before, a form, and a hook after on install, and a hook
// before, the place's settings, and a hook after on configure. Its tasks are
// real: the source is a repository with one commit, fetched with git and run
// with the mise of stubMise. hooks is what each task was told, in order.
type runFake struct {
	*fakeplatform.Server
	pkg   *fakeplatform.PackageRunContract
	log   string
	fails string
}

func newRunFake(t *testing.T) *runFake {
	t.Helper()
	scratch := t.TempDir()
	fake := &runFake{Server: fakeplatform.New(), log: filepath.Join(scratch, "hooks"), fails: filepath.Join(scratch, "fails")}
	if err := os.Mkdir(fake.fails, 0o755); err != nil {
		t.Fatal(err)
	}
	// One script for every task: it keeps what it was told, fails with the
	// words of the file a test left under its name, and otherwise answers.
	task := `name=$(basename "$0")
printf '%s\n' "$NP_HOOK_CONTEXT" >> "` + fake.log + `"
if [ -f "` + fake.fails + `/$name" ]; then cat "` + fake.fails + `/$name" >&2; exit 1; fi
echo "id=made-by-$name" >> "$NP_OUTPUT"
echo "created=true" >> "$NP_OUTPUT"
echo "$name=done" >> "$NP_OUTPUT"
`
	url, commit := packageSource(t, map[string]string{"prepare": task, "workflow": task, "bucket": task, "notify": task})
	stubMise(t)

	fake.pkg = &fakeplatform.PackageRunContract{
		ID:   "pkg-1",
		Slug: "feature-flags",
		Revisions: map[string]fakeplatform.PackageRunRevision{
			"rev-1": {Version: "0.1.0"},
			"rev-2": {Version: "0.2.0", Manifest: true},
			"rev-3": {Version: "0.3.0", Manifest: true},
		},
		DefaultRevisionID: "rev-2",
		Source:            fakeplatform.Item{"url": url, "reference": commit, "path": "pkg"},
		Install: []fakeplatform.PackageRunStep{
			{When: "before_install", Name: "prepare"},
			{Name: "settings-form", ResourceType: "provider_specification"},
			{When: "after_install", Name: "workflow"},
		},
		Configure: []fakeplatform.PackageRunStep{
			{When: "before_configure", Name: "bucket"},
			{Name: "settings", ResourceType: "provider"},
			{When: "after_configure", Name: "notify"},
		},
	}
	fakeplatform.RegisterPackageRuns(fake.Server, &fakeplatform.PackageInstallationContract{
		Revisions:         map[string]string{"rev-1": "0.1.0", "rev-2": "0.2.0", "rev-3": "0.3.0"},
		DefaultRevisionID: "rev-2",
		LiveServices:      map[string]int{},
	}, fake.pkg)
	t.Cleanup(fake.Close)
	return fake
}

// hooks is what each task was told since the last call, as
// "<action> <hook> <task> id=<id> from=<previous version>", and forgets it.
func (f *runFake) hooks(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(f.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(f.log)
	var told []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var context struct {
			Action  string         `json:"action"`
			Hook    string         `json:"hook"`
			Task    string         `json:"task"`
			ID      string         `json:"id"`
			Values  map[string]any `json:"values"`
			Package struct {
				Version  string `json:"version"`
				Previous string `json:"previous_version"`
			} `json:"package"`
		}
		if err := json.Unmarshal([]byte(line), &context); err != nil {
			t.Fatalf("a task was told %q: %v", line, err)
		}
		entry := fmt.Sprintf("%s %s %s id=%s", context.Action, context.Hook, context.Task, context.ID)
		if context.Action == "apply" {
			entry += fmt.Sprintf(" %s from=%s", context.Package.Version, context.Package.Previous)
		}
		if size, given := context.Values["size"]; given {
			entry += fmt.Sprintf(" size=%v", size)
		}
		told = append(told, entry)
	}
	return told
}

// failing makes a task fail with these words until healed.
func (f *runFake) failing(t *testing.T, task, words string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.fails, task), []byte(words+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *runFake) healed(task string) { _ = os.Remove(filepath.Join(f.fails, task)) }

// sent is the requests the provider made since the last call that are not
// reads, as "<METHOD> <path> <body>", and forgets them all.
func (f *runFake) writes() []string {
	var out []string
	for _, request := range f.Requests() {
		if request.Method != "GET" {
			out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s %s", request.Method, request.Path, strings.TrimSpace(request.Body))))
		}
	}
	return out
}

func expectHooks(t *testing.T, fake *runFake, want ...string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		got := fake.hooks(t)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			return fmt.Errorf("the tasks were told\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
		return nil
	}
}

func flagsInstallationConfig(extra string) string {
	return fmt.Sprintf(`
provider "nullplatform" {}

resource "nullplatform_package_installation" "flags" {
  nrn        = "organization=1:account=2"
  package_id = "pkg-1"
%s
}
`, extra)
}

// A version that keeps no manifest is installed exactly as it always was: the
// same create, the same move, the same delete, byte for byte, and no run. The
// one request added is the read that says the version keeps no manifest.
func TestFunctionalPackageRun_AVersionWithNoManifestIsInstalledAsBefore(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		CheckDestroy: func(*terraform.State) error {
			writes := fake.writes()
			if last := writes[len(writes)-1]; last != "DELETE /package_installations/inst-1" {
				return fmt.Errorf("destroy sent %q, want the plain delete", last)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: flagsInstallationConfig(`  default_revision_id = "rev-1"`),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsInstallation, "default_version", "0.1.0"),
					resource.TestCheckResourceAttr(flagsInstallation, "status", "active"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.#", "0"),
					resource.TestCheckResourceAttr(flagsInstallation, "outputs.%", "0"),
					resource.TestCheckResourceAttr(flagsInstallation, "meta", ""),
					func(*terraform.State) error {
						requests := fake.Requests()
						if first := requests[0]; first.Method != "GET" || first.Path != "/packages/pkg-1/revisions/rev-1" {
							return fmt.Errorf("first request = %s %s, want the read of the version", first.Method, first.Path)
						}
						want := `POST /package_installations {"nrn":"organization=1:account=2","package_id":"pkg-1","default_revision_id":"rev-1"}`
						if writes := fake.writes(); len(writes) != 1 || writes[0] != want {
							return fmt.Errorf("writes = %q, want only %q", writes, want)
						}
						return nil
					},
					expectHooks(t, fake),
				),
			},
		},
	})
}

// An omitted revision is the package's default, as the API resolves it: the
// default here keeps a manifest, so installing is a run. The platform creates
// the installation, the form and what the tasks made, in the manifest's order,
// and every task is told the same context the CLI's run tells it.
func TestFunctionalPackageRun_AVersionWithAManifestIsInstalledByRunningIt(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		CheckDestroy: func(*terraform.State) error {
			if left := fake.Items("package_installations"); len(left) != 0 {
				return fmt.Errorf("%d installation(s) left after destroy", len(left))
			}
			// What installing made is removed backwards, by the tasks that made it.
			return expectHooks(t, fake,
				"remove  workflow id=made-by-workflow",
				"remove  prepare id=made-by-prepare",
			)(nil)
		},
		Steps: []resource.TestStep{
			{
				Config: flagsInstallationConfig(""),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsInstallation, "id", "inst-1"),
					resource.TestCheckResourceAttr(flagsInstallation, "default_revision_id", "rev-2"),
					resource.TestCheckResourceAttr(flagsInstallation, "default_version", "0.2.0"),
					resource.TestCheckResourceAttr(flagsInstallation, "visible_to.0", "organization=1:account=2"),
					resource.TestCheckResourceAttr(flagsInstallation, "status", "active"),
					resource.TestCheckResourceAttr(flagsInstallation, "message", ""),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.#", "3"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.0.resource_type", "hook"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.0.name", "prepare"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.0.id", "made-by-prepare"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.1.ref", "provider_specification/settings-form"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.1.origin", "created"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.1.version", "0.2.0"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.2.name", "workflow"),
					resource.TestCheckResourceAttr(flagsInstallation, "outputs.%", "2"),
					resource.TestCheckResourceAttr(flagsInstallation, "outputs.prepare", "done"),
					resource.TestCheckResourceAttr(flagsInstallation, "outputs.workflow", "done"),
					expectHooks(t, fake,
						"apply before_install prepare id= 0.2.0 from=",
						"apply after_install workflow id= 0.2.0 from=",
					),
					func(*terraform.State) error {
						for _, write := range fake.writes() {
							if !strings.HasPrefix(write, "POST /package_installations/install ") {
								return fmt.Errorf("the provider sent %q: a run writes the installation itself", write)
							}
						}
						return nil
					},
				),
			},
			{
				// Moving to another version is a run too: it is told the version
				// it moves from, and each task the id it answered before.
				Config: flagsInstallationConfig(`  default_revision_id = "rev-3"`),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsInstallation, "id", "inst-1"),
					resource.TestCheckResourceAttr(flagsInstallation, "default_version", "0.3.0"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.1.version", "0.3.0"),
					expectHooks(t, fake,
						"apply before_install prepare id=made-by-prepare 0.3.0 from=0.2.0",
						"apply after_install workflow id=made-by-workflow 0.3.0 from=0.2.0",
					),
				),
			},
			{
				// Visibility alone is no run: one patch, and no task.
				Config: flagsInstallationConfig(`  default_revision_id = "rev-3"
  visible_to          = ["organization=1:account=2", "organization=1:account=7"]`),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsInstallation, "visible_to.#", "2"),
					expectHooks(t, fake),
				),
			},
			{
				ResourceName:            flagsInstallation,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"no_hooks", "imports"},
			},
		},
	})
}

// What a run is asked beside the package: the installation's parameters, a
// component to use as it is, and visibility, which the run says nothing of.
func TestFunctionalPackageRun_ParametersImportsAndVisibilityGoWithTheRun(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{
				Config: flagsInstallationConfig(`  visible_to = ["organization=1"]
  meta       = jsonencode({ time_zone = "UTC", retries = 3 })
  imports    = { "settings-form" = "spec-9" }`),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsInstallation, "visible_to.0", "organization=1"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.1.id", "spec-9"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.1.origin", "imported"),
					func(*terraform.State) error {
						writes := fake.writes()
						if !strings.Contains(writes[0], `"imports":{"settings-form":"spec-9"}`) || !strings.Contains(writes[0], `"meta":{"retries":3,"time_zone":"UTC"}`) {
							return fmt.Errorf("the run was asked %q", writes[0])
						}
						if last := writes[len(writes)-1]; last != `PATCH /package_installations/inst-1 {"visible_to":["organization=1"]}` {
							return fmt.Errorf("the last write was %q, want the patch of visibility", last)
						}
						return nil
					},
				),
			},
			{
				// Other parameters install again, and nothing else is patched.
				Config: flagsInstallationConfig(`  visible_to = ["organization=1"]
  meta       = jsonencode({ time_zone = "America/Argentina/Buenos_Aires" })
  imports    = { "settings-form" = "spec-9" }`),
				Check: func(*terraform.State) error {
					_ = fake.hooks(t)
					stored := fmt.Sprint(fake.Items("package_installations")[0]["meta"])
					if !strings.Contains(stored, "Buenos_Aires") {
						return fmt.Errorf("the installation keeps meta %s", stored)
					}
					for _, write := range fake.writes() {
						if strings.HasPrefix(write, "PATCH ") && strings.Contains(write, "meta") {
							return fmt.Errorf("the provider patched what the run moves: %q", write)
						}
					}
					return nil
				},
			},
		},
	})
}

// A version that keeps no manifest takes its parameters the plain way: on the
// create, and on a patch.
func TestFunctionalPackageRun_ParametersOfAVersionWithNoManifestArePatched(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{
				Config: flagsInstallationConfig(`  default_revision_id = "rev-1"
  meta                = "{\"time_zone\": \"UTC\"}"`),
				Check: func(*terraform.State) error {
					want := `POST /package_installations {"nrn":"organization=1:account=2","package_id":"pkg-1","default_revision_id":"rev-1","meta":{"time_zone":"UTC"}}`
					if writes := fake.writes(); writes[0] != want {
						return fmt.Errorf("create sent %q, want %q", writes[0], want)
					}
					return nil
				},
			},
			{
				Config: flagsInstallationConfig(`  default_revision_id = "rev-1"
  meta                = jsonencode({ time_zone = "Europe/Madrid" })`),
				Check: func(*terraform.State) error {
					writes := fake.writes()
					if last := writes[len(writes)-1]; last != `PATCH /package_installations/inst-1 {"meta":{"time_zone":"Europe/Madrid"}}` {
						return fmt.Errorf("update sent %q", last)
					}
					return nil
				},
			},
		},
	})
}

// With no_hooks no task runs, so the machine needs neither git nor mise, and
// what the platform creates is still created.
func TestFunctionalPackageRun_NoHooksLeavesTheTasksOut(t *testing.T) {
	fake := newRunFake(t)
	withoutOnPath(t, "git", "mise")

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{{
			Config: flagsInstallationConfig(`  no_hooks = true`),
			Check: resource.ComposeTestCheckFunc(
				resource.TestCheckResourceAttr(flagsInstallation, "status", "active"),
				resource.TestCheckResourceAttr(flagsInstallation, "resources.#", "1"),
				resource.TestCheckResourceAttr(flagsInstallation, "resources.0.name", "settings-form"),
				expectHooks(t, fake),
			),
		}},
	})
}

// A task that fails stops the run: the apply fails with the hook, the task and
// the task's own last line, and the installation says failed. Applying again
// installs again.
func TestFunctionalPackageRun_AFailedInstallIsRecordedAndInstalledAgain(t *testing.T) {
	fake := newRunFake(t)
	fake.failing(t, "workflow", "the workflow engine refused the definition")

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{
				Config:      flagsInstallationConfig(""),
				ExpectError: wrapped("installing feature-flags 0.2.0 at organization=1:account=2: after_install, task workflow: the workflow engine refused the definition"),
			},
			{
				PreConfig: func() {
					installation := fake.Items("package_installations")[0]
					if installation["status"] != "failed" || !strings.Contains(fmt.Sprint(installation["message"]), "refused the definition") {
						t.Errorf("the installation says %v: %v", installation["status"], installation["message"])
					}
					fake.healed("workflow")
				},
				Config: flagsInstallationConfig(""),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsInstallation, "status", "active"),
					resource.TestCheckResourceAttr(flagsInstallation, "resources.#", "3"),
				),
			},
		},
	})
}

// A move that fails leaves the installation failed on the new version, where
// the configuration already is: the next plan still has an update, and applying
// it installs again.
func TestFunctionalPackageRun_AFailedMoveIsPlannedAgain(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{Config: flagsInstallationConfig("")},
			{
				PreConfig:   func() { fake.failing(t, "prepare", "the cluster is not reachable") },
				Config:      flagsInstallationConfig(`  default_revision_id = "rev-3"`),
				ExpectError: wrapped("before_install, task prepare: the cluster is not reachable"),
			},
			{
				PreConfig: func() { fake.healed("prepare"); _ = fake.hooks(t) },
				Config:    flagsInstallationConfig(`  default_revision_id = "rev-3"`),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsInstallation, "status", "active"),
					resource.TestCheckResourceAttr(flagsInstallation, "default_version", "0.3.0"),
					expectHooks(t, fake,
						"apply before_install prepare id=made-by-prepare 0.3.0 from=0.3.0",
						"apply after_install workflow id=made-by-workflow 0.3.0 from=0.3.0",
					),
				),
			},
		},
	})
}

// An installation that says failed and whose version keeps no manifest has no
// run to do again: it plans nothing.
func TestFunctionalPackageRun_AFailedInstallationWithNoManifestPlansNothing(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{Config: flagsInstallationConfig(`  default_revision_id = "rev-1"`)},
			{
				PreConfig:        func() { fake.Items("package_installations")[0]["status"] = "failed" },
				Config:           flagsInstallationConfig(`  default_revision_id = "rev-1"`),
				ConfigPlanChecks: emptyPlan,
				Check:            resource.TestCheckResourceAttr(flagsInstallation, "status", "failed"),
			},
		},
	})
}

// A manifest that carries ${api_key} asks for the key: a provider that has
// one gives it only then, and one that has none says what to configure.
func TestFunctionalPackageRun_TheKeyAManifestAsksFor(t *testing.T) {
	fake := newRunFake(t)
	fake.pkg.NeedsKey = true

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{{
			Config:      flagsInstallationConfig(""),
			ExpectError: wrapped("the provider has no API key to give"),
		}},
	})

	withKey := newTestClient(fake.HTTP())
	withKey.ApiKey = "the-key"
	fake.pkg.Keys = nil
	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactoriesWith(withKey),
		Steps: []resource.TestStep{{
			Config: flagsInstallationConfig(""),
			Check: func(*terraform.State) error {
				if fake.pkg.Keys[0] != "" || fake.pkg.Keys[1] != "the-key" {
					return fmt.Errorf("the key was sent as %q: want it only once the run asked", fake.pkg.Keys[:2])
				}
				return nil
			},
		}},
	})
}

// A run that outlasts one request hands itself back, and is asked again.
func TestFunctionalPackageRun_ARunThatHandsItselfBackGoesOn(t *testing.T) {
	fake := newRunFake(t)
	fake.pkg.HandsBack = true

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{{
			Config: flagsInstallationConfig(""),
			Check:  resource.TestCheckResourceAttr(flagsInstallation, "resources.#", "3"),
		}},
	})
}

// A run finds its package by slug. Two packages of the slug visible at the nrn
// name none, and the provider says so before anything is asked to run.
func TestFunctionalPackageRun_ASlugThatNamesTwoPackagesIsRefusedBeforeTheRun(t *testing.T) {
	fake := newRunFake(t)
	fake.pkg.Namesakes = []string{"pkg-2"}

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{{
			Config:      flagsInstallationConfig(""),
			ExpectError: wrapped("2 packages with slug feature-flags are visible at organization=1:account=2"),
		}},
	})
	if writes := fake.writes(); len(writes) != 0 {
		t.Errorf("the provider wrote %q", writes)
	}
}

// Uninstalling is refused while the package is configured for a place nobody
// removed, in the API's words, and the installation stays.
func TestFunctionalPackageRun_UninstallIsRefusedWhileAPlaceIsConfigured(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{Config: flagsInstallationConfig("")},
			{
				PreConfig: func() {
					fake.Seed("package_configurations", "conf-9", fakeplatform.Item{
						"package_id": "pkg-1", "installation_id": "inst-1", "nrn": "organization=1:account=2",
						"dimensions": map[string]any{"environment": "production"},
					})
				},
				Config:      flagsInstallationConfig(""),
				Destroy:     true,
				ExpectError: wrapped("uninstalling feature-flags at organization=1:account=2: feature-flags is configured for 1 place(s) there (organization=1:account=2 [environment=production]): remove each with `np package unconfigure`, or pass --all"),
			},
			{
				PreConfig: func() { fake.Seed("package_configurations", "conf-9", fakeplatform.Item{"package_id": "other"}) },
				Config:    flagsInstallationConfig(""),
			},
		},
	})
}

// A task that cannot remove what it made leaves it: the apply says what is
// still there, with its id, and the installation is gone.
func TestFunctionalPackageRun_AnUninstallThatLeavesSomethingSaysWhat(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		CheckDestroy:      func(*terraform.State) error { return nil },
		Steps: []resource.TestStep{
			{Config: flagsInstallationConfig("")},
			{
				PreConfig:   func() { fake.failing(t, "prepare", "the namespace still has workloads") },
				Config:      flagsInstallationConfig(""),
				Destroy:     true,
				ExpectError: regexp.MustCompile(`(?s)` + wrapped("the installation is deleted, and not everything it created could be removed: task prepare: the namespace still has workloads").String() + `.*Still there:.*` + wrapped("hook prepare (made-by-prepare), of the installation").String()),
			},
		},
	})
}

// A package whose versions cannot be read is installed the plain way, as it
// always was: the apply does not fail for a read it never made before.
func TestFunctionalPackageRun_APackageThatCannotBeReadIsInstalledAsBefore(t *testing.T) {
	fake := newRunFake(t)
	fake.pkg.Unreadable = true

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{
				Config: flagsInstallationConfig(""),
				Check: func(*terraform.State) error {
					want := `POST /package_installations {"nrn":"organization=1:account=2","package_id":"pkg-1"}`
					if writes := fake.writes(); len(writes) != 1 || writes[0] != want {
						return fmt.Errorf("writes = %q, want only %q", writes, want)
					}
					return nil
				},
			},
			{
				Config: flagsInstallationConfig(`  default_revision_id = "rev-3"`),
				Check: func(*terraform.State) error {
					writes := fake.writes()
					if last := writes[len(writes)-1]; last != `PATCH /package_installations/inst-1 {"default_revision_id":"rev-3"}` {
						return fmt.Errorf("update sent %q, want the plain patch", last)
					}
					return nil
				},
			},
		},
	})
}
