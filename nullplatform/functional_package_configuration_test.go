package nullplatform

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// flagsPlaceConfig installs the package at the account and configures it for
// production in a namespace below it.
func flagsPlaceConfig(installation, place string) string {
	return fmt.Sprintf(`
provider "nullplatform" {}

resource "nullplatform_package_installation" "flags" {
  nrn        = "organization=1:account=2"
  package_id = "pkg-1"
%s
}

resource "nullplatform_package_configuration" "production" {
  package_id = nullplatform_package_installation.flags.package_id
  nrn        = "organization=1:account=2:namespace=3"
  dimensions = { environment = "production" }
%s
}
`, installation, place)
}

// Configuring a place is a run of the manifest the installed version keeps:
// the platform records the place with what it created there, and the tasks of
// before_configure and after_configure run on this machine, told the place and
// its values. Other values configure the place again; destroying removes what
// configuring made, the last made first, and then the place.
func TestFunctionalPackageConfiguration_APlaceIsConfiguredByRunningTheManifest(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		CheckDestroy: func(*terraform.State) error {
			if left := fake.Items("package_configurations"); len(left) != 0 {
				return fmt.Errorf("%d place(s) left after destroy", len(left))
			}
			return expectHooks(t, fake,
				"remove  notify id=made-by-notify",
				"remove  bucket id=made-by-bucket",
				"remove  workflow id=made-by-workflow",
				"remove  prepare id=made-by-prepare",
			)(nil)
		},
		Steps: []resource.TestStep{
			{
				Config: flagsPlaceConfig("", `  values = jsonencode({ size = "small" })`),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsConfiguration, "id", "conf-1"),
					resource.TestCheckResourceAttr(flagsConfiguration, "installation_id", "inst-1"),
					resource.TestCheckResourceAttr(flagsConfiguration, "version", "0.2.0"),
					resource.TestCheckResourceAttr(flagsConfiguration, "status", "active"),
					resource.TestCheckResourceAttr(flagsConfiguration, "message", ""),
					resource.TestCheckResourceAttr(flagsConfiguration, "dimensions.environment", "production"),
					resource.TestCheckResourceAttr(flagsConfiguration, "resources.#", "3"),
					resource.TestCheckResourceAttr(flagsConfiguration, "resources.1.ref", "provider/settings"),
					resource.TestCheckResourceAttr(flagsConfiguration, "resources.1.origin", "created"),
					resource.TestCheckResourceAttr(flagsConfiguration, "outputs.bucket", "done"),
					resource.TestCheckResourceAttr(flagsConfiguration, "outputs.notify", "done"),
					expectHooks(t, fake,
						"apply before_install prepare id= 0.2.0 from=",
						"apply after_install workflow id= 0.2.0 from=",
						"apply before_configure bucket id= 0.2.0 from= size=small",
						"apply after_configure notify id= 0.2.0 from= size=small",
					),
				),
			},
			{
				// The same document written another way is no change.
				Config:           flagsPlaceConfig("", `  values = "{ \"size\" : \"small\" }"`),
				ConfigPlanChecks: emptyPlan,
			},
			{
				Config: flagsPlaceConfig("", `  values = jsonencode({ size = "large" })`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(flagsConfiguration, plancheck.ResourceActionUpdate),
					plancheck.ExpectResourceAction(flagsInstallation, plancheck.ResourceActionNoop),
				}},
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsConfiguration, "id", "conf-1"),
					expectHooks(t, fake,
						"apply before_configure bucket id=made-by-bucket 0.2.0 from=0.2.0 size=large",
						"apply after_configure notify id=made-by-notify 0.2.0 from=0.2.0 size=large",
					),
				),
			},
			{
				ResourceName:            flagsConfiguration,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"values", "no_hooks", "imports"},
			},
		},
	})
}

// A place that gives its installation's default_version as its version is
// configured again in the same apply that moves the installation.
func TestFunctionalPackageConfiguration_APlaceMovesWithItsInstallation(t *testing.T) {
	fake := newRunFake(t)
	place := `  version = nullplatform_package_installation.flags.default_version`

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{
				Config: flagsPlaceConfig("", place),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsConfiguration, "version", "0.2.0"),
					func(*terraform.State) error { _ = fake.hooks(t); return nil },
				),
			},
			{
				Config: flagsPlaceConfig(`  default_revision_id = "rev-3"`, place),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(flagsInstallation, plancheck.ResourceActionUpdate),
					plancheck.ExpectResourceAction(flagsConfiguration, plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsInstallation, "default_version", "0.3.0"),
					resource.TestCheckResourceAttr(flagsConfiguration, "version", "0.3.0"),
					resource.TestCheckResourceAttr(flagsConfiguration, "resources.1.version", "0.3.0"),
					expectHooks(t, fake,
						"apply before_install prepare id=made-by-prepare 0.3.0 from=0.2.0",
						"apply after_install workflow id=made-by-workflow 0.3.0 from=0.2.0",
						"apply before_configure bucket id=made-by-bucket 0.3.0 from=0.2.0",
						"apply after_configure notify id=made-by-notify 0.3.0 from=0.2.0",
					),
				),
			},
		},
	})
}

// A place is configured with the version its installation is on, whatever
// `version` says: one that says another is an error, not a silent mismatch.
func TestFunctionalPackageConfiguration_AVersionTheInstallationIsNotOnIsRefused(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{{
			Config:      flagsPlaceConfig("", `  version = "9.9.9"`),
			ExpectError: wrapped("the place was configured with feature-flags 0.2.0, the version its installation is on, and `version` says 9.9.9: move the installation to 9.9.9 first, or give its `default_version`"),
		}},
	})
}

// The refusals of the run are the operator's answer, word for word.
func TestFunctionalPackageConfiguration_RefusalsSurfaceTheAPIMessage(t *testing.T) {
	alone := `
provider "nullplatform" {}

resource "nullplatform_package_configuration" "production" {
  package_id = "pkg-1"
  nrn        = "organization=1:account=2:namespace=3"
}
`
	t.Run("not installed", func(t *testing.T) {
		fake := newRunFake(t)
		resource.UnitTest(t, resource.TestCase{
			ProviderFactories: functionalFactories(fake.Server),
			Steps: []resource.TestStep{{
				Config:      alone,
				ExpectError: wrapped("configuring feature-flags at organization=1:account=2:namespace=3: feature-flags is not installed at organization=1:account=2:namespace=3 or above: run `np package install feature-flags` first"),
			}},
		})
	})
	t.Run("a version that keeps no manifest", func(t *testing.T) {
		fake := newRunFake(t)
		resource.UnitTest(t, resource.TestCase{
			ProviderFactories: functionalFactories(fake.Server),
			Steps: []resource.TestStep{{
				Config:      flagsPlaceConfig(`  default_revision_id = "rev-1"`, ""),
				ExpectError: wrapped("version 0.1.0 of feature-flags keeps no manifest"),
			}},
		})
	})
	t.Run("a package that is not there", func(t *testing.T) {
		fake := newRunFake(t)
		fake.pkg.ID = "pkg-other"
		resource.UnitTest(t, resource.TestCase{
			ProviderFactories: functionalFactories(fake.Server),
			Steps: []resource.TestStep{{
				Config:      alone,
				ExpectError: wrapped("Package not found"),
			}},
		})
	})
}

// A task that fails stops the run: the apply fails with the hook, the task and
// the task's own last line, and the place says failed. Applying again
// configures it again.
func TestFunctionalPackageConfiguration_AFailedConfigureIsRecordedAndDoneAgain(t *testing.T) {
	fake := newRunFake(t)
	fake.failing(t, "notify", "the channel refused the selector")

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{
				Config:      flagsPlaceConfig("", ""),
				ExpectError: wrapped("configuring feature-flags at organization=1:account=2:namespace=3: after_configure, task notify: the channel refused the selector"),
			},
			{
				PreConfig: func() {
					if place := fake.Items("package_configurations")[0]; place["status"] != "failed" {
						t.Errorf("the place says %v", place["status"])
					}
					fake.healed("notify")
				},
				Config: flagsPlaceConfig("", ""),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsConfiguration, "status", "active"),
					resource.TestCheckResourceAttr(flagsConfiguration, "resources.#", "3"),
				),
			},
		},
	})
}

// A place that says failed plans an update with nothing else changed: applying
// configures it again. One whose update failed keeps what it had in the state.
func TestFunctionalPackageConfiguration_AFailedPlaceIsPlannedAgain(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{Config: flagsPlaceConfig("", `  values = jsonencode({ size = "small" })`)},
			{
				PreConfig:   func() { fake.failing(t, "bucket", "the bucket is in another region") },
				Config:      flagsPlaceConfig("", `  values = jsonencode({ size = "large" })`),
				ExpectError: wrapped("before_configure, task bucket: the bucket is in another region"),
			},
			{
				PreConfig: func() { fake.healed("bucket"); _ = fake.hooks(t) },
				Config:    flagsPlaceConfig("", `  values = jsonencode({ size = "large" })`),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(flagsConfiguration, "status", "active"),
					expectHooks(t, fake,
						"apply before_configure bucket id=made-by-bucket 0.2.0 from=0.2.0 size=large",
						"apply after_configure notify id=made-by-notify 0.2.0 from=0.2.0 size=large",
					),
				),
			},
			{
				PreConfig: func() { fake.Items("package_configurations")[0]["status"] = "failed" },
				Config:    flagsPlaceConfig("", `  values = jsonencode({ size = "large" })`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(flagsConfiguration, plancheck.ResourceActionUpdate),
				}},
				Check: resource.TestCheckResourceAttr(flagsConfiguration, "status", "active"),
			},
		},
	})
}

// A place removed by someone else is configured again by the next apply.
func TestFunctionalPackageConfiguration_RemovedOutOfBandIsConfiguredAgain(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{Config: flagsPlaceConfig("", "")},
			{
				PreConfig: func() {
					req, _ := http.NewRequest(http.MethodDelete, fake.URL()+PACKAGE_CONFIGURATION_PATH+"/conf-1", nil)
					res, err := fake.HTTP().Client().Do(req)
					if err != nil || res.StatusCode >= 300 {
						t.Fatalf("removing the place out of band: %v %v", res, err)
					}
				},
				Config: flagsPlaceConfig("", ""),
				Check:  resource.TestCheckResourceAttr(flagsConfiguration, "id", "conf-2"),
			},
		},
	})
}

// With no_hooks no task runs for the place, on configure or on removal, and a
// component the place already has is used as it is.
func TestFunctionalPackageConfiguration_NoHooksAndImports(t *testing.T) {
	fake := newRunFake(t)
	withoutOnPath(t, "git", "mise")

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		CheckDestroy:      expectHooks(t, fake),
		Steps: []resource.TestStep{{
			Config: flagsPlaceConfig(`  no_hooks = true`, `  no_hooks = true
  imports  = { settings = "provider-7" }`),
			Check: resource.ComposeTestCheckFunc(
				resource.TestCheckResourceAttr(flagsConfiguration, "resources.#", "1"),
				resource.TestCheckResourceAttr(flagsConfiguration, "resources.0.id", "provider-7"),
				resource.TestCheckResourceAttr(flagsConfiguration, "resources.0.origin", "imported"),
				expectHooks(t, fake),
			),
		}},
	})
}

// A place with no dimensions is everything under the nrn, and it is another
// place than the same nrn with dimensions.
func TestFunctionalPackageConfiguration_APlaceWithNoDimensions(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{{
			Config: flagsPlaceConfig("", "") + `
resource "nullplatform_package_configuration" "everything" {
  package_id = nullplatform_package_installation.flags.package_id
  nrn        = "organization=1:account=2:namespace=3"
  depends_on = [nullplatform_package_configuration.production]
}
`,
			Check: resource.ComposeTestCheckFunc(
				resource.TestCheckResourceAttr(flagsConfiguration, "id", "conf-1"),
				resource.TestCheckResourceAttr("nullplatform_package_configuration.everything", "id", "conf-2"),
				resource.TestCheckResourceAttr("nullplatform_package_configuration.everything", "dimensions.%", "0"),
			),
		}},
	})
}

// A task that cannot remove what it made stops the removal: the place stays,
// recorded as failed, and the apply says why in the task's words. Applying
// again configures it again.
func TestFunctionalPackageConfiguration_ARemovalThatFailsKeepsThePlace(t *testing.T) {
	fake := newRunFake(t)

	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: functionalFactories(fake.Server),
		Steps: []resource.TestStep{
			{Config: flagsPlaceConfig("", "")},
			{
				PreConfig:   func() { fake.failing(t, "notify", "the channel still has subscribers") },
				Config:      flagsPlaceConfig("", ""),
				Destroy:     true,
				ExpectError: wrapped("removing the place feature-flags was configured for at organization=1:account=2:namespace=3: task notify: the channel still has subscribers"),
			},
			{
				PreConfig: func() {
					if places := fake.Items("package_configurations"); len(places) != 1 || places[0]["status"] != "failed" {
						t.Errorf("the places are %v, want the one, failed", places)
					}
					fake.healed("notify")
				},
				Config: flagsPlaceConfig("", ""),
				Check:  resource.TestCheckResourceAttr(flagsConfiguration, "status", "active"),
			},
		},
	})
}
