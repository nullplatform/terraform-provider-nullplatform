package nullplatform

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
)

func resourcePackageConfiguration() *schema.Resource {
	return &schema.Resource{
		Description: "Configures an installed package for a place: an NRN and, optionally, its " +
			"dimensions. It is what `np package configure` does: the platform runs the manifest the " +
			"installed version keeps, creates what it says for configure at the place with `values` " +
			"filled in (the place's settings, the channel of its agent), and records the place with " +
			"what it created (`resources`, `outputs`, `status`). Changing `values` configures the " +
			"place again; destroying removes what configuring created there, then the place.\n\n" +
			"The package must be installed at the NRN or above it, by a " +
			"`nullplatform_package_installation` or otherwise, and its installed version must keep a " +
			"manifest (one published with `np package publish`). The tasks the manifest names as " +
			"hooks (`before_configure`, `after_configure`) run on the machine that runs Terraform, " +
			"from the commit the version pins: it needs `git`, read access to the package's " +
			"repository and `mise`, or `no_hooks`.",

		CreateContext: packageConfigurationResourceCreate,
		ReadContext:   packageConfigurationResourceRead,
		UpdateContext: packageConfigurationResourceUpdate,
		DeleteContext: packageConfigurationResourceDelete,

		Importer: &schema.ResourceImporter{
			StateContext: schema.ImportStatePassthroughContext,
		},

		CustomizeDiff: packageConfigurationCustomizeDiff,

		Schema: map[string]*schema.Schema{
			"package_id": {
				Type:     schema.TypeString,
				Required: true,
				ForceNew: true,
				Description: "The package to configure. Take it from the installation " +
					"(`nullplatform_package_installation.<name>.package_id`) so the place is configured " +
					"after the package is installed. Changing it is another configuration.",
			},
			"nrn": {
				Type:     schema.TypeString,
				Required: true,
				ForceNew: true,
				Description: "The place's NRN: the NRN the package is installed at, or one below it. " +
					"With `dimensions` it is the place. Changing it configures another place.",
			},
			"dimensions": {
				Type:     schema.TypeMap,
				Optional: true,
				ForceNew: true,
				Elem:     &schema.Schema{Type: schema.TypeString},
				Description: "The dimensions the place is for (`{ environment = \"production\" }`). " +
					"Omitted: everything under `nrn`. Changing them configures another place.",
			},
			"values": {
				Type:             schema.TypeString,
				Optional:         true,
				ValidateFunc:     validation.StringIsJSON,
				DiffSuppressFunc: suppressEquivalentJSON,
				Description: "The package's values at the place, as a JSON object " +
					"(`jsonencode({ settings = { size = \"large\" } })`): what its manifest reads as " +
					"`${values.…}`, by the names the package chose. The platform keeps them in the " +
					"package's own forms and does not answer them with the place, so a value changed " +
					"outside Terraform is not seen. A value the place already has and this leaves out " +
					"keeps what it had. Like `nullplatform_provider_config`'s `attributes` it is not " +
					"marked sensitive: a secret given here shows in plans and is kept in the state.",
			},
			"version": {
				Type:     schema.TypeString,
				Optional: true,
				Computed: true,
				Description: "The version of the package the place is configured with: always the " +
					"version of the installation that governs it. Give it that installation's " +
					"`default_version` to have the place configured again when the installation moves " +
					"to another version. A version the installation is not on is refused. Omitted, it " +
					"only reports the version.",
			},
			"imports":  packageRunImportsSchema("configure"),
			"no_hooks": packageRunNoHooksSchema("configuring and removing the place"),
			"installation_id": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "The installation the place was configured with: the one of the package nearest to `nrn`.",
			},
			"status": packageRunStatusSchema("place", "active, failed (a step of configuring did not finish: `message` says why) or inactive. A failed place plans an update, which configures it again."),
			"message": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "Why configuring did not finish, as the platform or the package's task worded it. Empty when it finished.",
			},
			"resources": packageRunResourcesSchema("configuring the place"),
			"outputs":   packageRunOutputsSchema("configuring the place"),
		},
	}
}

// packageConfigurationCustomizeDiff plans the run an update leads to: what
// configuring again rewrites is known after apply. A place whose last run did
// not end plans an update of its own: applying configures it again.
func packageConfigurationCustomizeDiff(_ context.Context, d *schema.ResourceDiff, _ interface{}) error {
	if d.Id() == "" {
		return nil
	}
	status, _ := d.Get("status").(string)
	if !packageRunUnfinished(status) && !packageJSONChanges(d, "values") && !d.HasChanges("version", "imports", "no_hooks") {
		return nil
	}
	if d.GetRawConfig().GetAttr("version").IsNull() {
		return packageRunPlansAgain(d, "version")
	}
	return packageRunPlansAgain(d)
}

func packageConfigurationResourceCreate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	return packageConfigurationRun(ctx, d, m.(NullOps))
}

func packageConfigurationResourceUpdate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	diags := packageConfigurationRun(ctx, d, m.(NullOps))
	if diags.HasError() {
		// What was asked is not what is there: the next plan reads it again.
		d.Partial(true)
	}
	return diags
}

// packagePlace is the place of a configuration as a run is asked for it.
func packagePlace(d *schema.ResourceData, slug string) map[string]any {
	body := map[string]any{"nrn": d.Get("nrn").(string), "slug": slug}
	if dimensions := d.Get("dimensions").(map[string]interface{}); len(dimensions) > 0 {
		body["dimensions"] = dimensions
	}
	return body
}

// packageConfigurationRun configures the place by running the manifest the
// installed version keeps: the platform places what the manifest creates on
// configure, runs its hooks through this machine and records the place. What
// the run left is read back whether it ended or not.
func packageConfigurationRun(ctx context.Context, d *schema.ResourceData, nullOps NullOps) diag.Diagnostics {
	nrn := d.Get("nrn").(string)
	slug, err := packageRunSlug(nullOps, d.Get("package_id").(string), nrn)
	if err != nil {
		return diag.FromErr(err)
	}
	body := packageRunOptions(d, packagePlace(d, slug))
	if values := d.Get("values").(string); values != "" {
		body["values"] = json.RawMessage(values)
	}

	result, runErr := nullOps.RunPackageCommand(ctx, PACKAGE_CONFIGURE_PATH, body)
	if id, _ := result["configuration_id"].(string); id != "" {
		d.SetId(id)
	}
	if d.Id() == "" {
		if runErr == nil {
			runErr = errors.New("the run ended and answered no configuration")
		}
		return diag.Errorf("configuring %s at %s: %v", slug, nrn, runErr)
	}

	var diags diag.Diagnostics
	if runErr != nil {
		// The place is there, recorded as failed with what was placed.
		diags = diag.Errorf("configuring %s at %s: %v", slug, nrn, runErr)
	}
	asked := configuredString(d, "version")
	diags = append(diags, packageConfigurationResourceRead(ctx, d, nullOps)...)
	if with := d.Get("version").(string); !diags.HasError() && asked != "" && asked != with {
		return append(diags, diag.Errorf("the place was configured with %s %s, the version its installation is on, and `version` says %s: move the installation to %s first, or give its `default_version`", slug, with, asked, asked)...)
	}
	return diags
}

func packageConfigurationResourceRead(_ context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	nullOps := m.(NullOps)

	configuration, err := nullOps.GetPackageConfiguration(d.Id())
	if errors.Is(err, errPackageConfigurationNotFound) {
		d.SetId("")
		return nil
	}
	if err != nil {
		return diag.FromErr(err)
	}
	fields := map[string]interface{}{
		"package_id":      configuration.PackageID,
		"nrn":             configuration.Nrn,
		"dimensions":      configuration.Dimensions,
		"version":         configuration.Version,
		"installation_id": configuration.InstallationID,
		"status":          configuration.Status,
		"message":         configuration.Message,
		"resources":       packageRunResources(configuration.Resources),
		"outputs":         packageRunOutputs(configuration.Outputs),
	}
	for key, value := range fields {
		if err := d.Set(key, value); err != nil {
			return diag.FromErr(err)
		}
	}
	return nil
}

func packageConfigurationResourceDelete(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	nullOps := m.(NullOps)

	nrn := d.Get("nrn").(string)
	slug, err := packageRunSlug(nullOps, d.Get("package_id").(string), nrn)
	if err != nil {
		return diag.FromErr(err)
	}
	// Removing the place is a run too: what configuring created there is
	// removed, the last created first, and the package's tasks are told to
	// remove theirs. Then the place stops being configured.
	body := packagePlace(d, slug)
	if d.Get("no_hooks").(bool) {
		body["no_hooks"] = true
	}
	if _, err := nullOps.RunPackageCommand(ctx, PACKAGE_UNCONFIGURE_PATH, body); err != nil {
		return diag.Errorf("removing the place %s was configured for at %s: %v", slug, nrn, err)
	}
	d.SetId("")
	return nil
}
