package nullplatform

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/nullplatform/terraform-provider-nullplatform/internal/fakeplatform"
)

func newAccountFake(t *testing.T) (*fakeplatform.Server, map[string]func() (*schema.Provider, error)) {
	t.Helper()
	fake := fakeplatform.New()
	fakeplatform.RegisterAccounts(fake)
	t.Cleanup(fake.Close)
	factories := map[string]func() (*schema.Provider, error){
		"nullplatform": func() (*schema.Provider, error) {
			provider := Provider()
			provider.ConfigureContextFunc = func(_ context.Context, _ *schema.ResourceData) (any, diag.Diagnostics) {
				client := newTestClient(fake.HTTP())
				client.cachedOrgID = "42"
				return client, nil
			}
			return provider, nil
		},
	}
	return fake, factories
}

func accountConfig(status string) string {
	line := ""
	if status != "" {
		line = fmt.Sprintf("status = %q", status)
	}
	return fmt.Sprintf(`
provider "nullplatform" {}

resource "nullplatform_account" "test" {
  name                = "billing"
  repository_prefix   = "acme"
  repository_provider = "github"
  slug                = "billing"
  %s
}
`, line)
}

// An account requested inactive ends up inactive, although the API creates
// every account active; a later status change updates it in place.
func TestFunctionalAccount_StatusInactiveFromCreate(t *testing.T) {
	fake, factories := newAccountFake(t)
	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: accountConfig("inactive"),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("nullplatform_account.test", "status", "inactive"),
					func(_ *terraform.State) error {
						for _, item := range fake.Items("account") {
							if item["status"] != "inactive" {
								return fmt.Errorf("the platform holds status %v, want inactive", item["status"])
							}
						}
						return nil
					},
				),
			},
			{
				Config: accountConfig("active"),
				Check:  resource.TestCheckResourceAttr("nullplatform_account.test", "status", "active"),
			},
		},
	})
}

// Without status the account is created exactly as before (no follow-up
// request) and reads back the platform's status without a diff.
func TestFunctionalAccount_NoStatusKeepsThePlatformDefault(t *testing.T) {
	fake, factories := newAccountFake(t)
	resource.UnitTest(t, resource.TestCase{
		ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: accountConfig(""),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("nullplatform_account.test", "status", "active"),
					func(_ *terraform.State) error {
						for _, r := range fake.Requests() {
							if r.Method == "PATCH" {
								return fmt.Errorf("unexpected PATCH %s", r.Path)
							}
							if r.Method == "POST" && strings.Contains(r.Body, "status") {
								return fmt.Errorf("the create should not send a status, got %s", r.Body)
							}
						}
						return nil
					},
				),
			},
		},
	})
}
