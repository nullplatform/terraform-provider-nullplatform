package nullplatform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
)

func resourcePackageInstallation() *schema.Resource {
	return &schema.Resource{
		Description: "Installs a package at an NRN of the caller's organization: the organization's own " +
			"row for that package, saying where its specification is usable (`visible_to`) and which " +
			"revision new services there are born with (`default_revision_id`). Installing copies " +
			"nothing — the specification, its actions and its artifacts stay the publisher's. A " +
			"package published for every organization (`visible_to` `organization=*`) is usable " +
			"only where it is installed; look it up with the `nullplatform_package` data source's " +
			"`visible_at`. Publishing a new revision, or the publisher moving its own default, " +
			"moves no installation: change `default_revision_id` here to move new services, and " +
			"roll existing services out one by one. Destroying uninstalls; the API refuses while a " +
			"live service born from the installation remains.\n\n" +
			"A version that keeps a manifest (one published with `np package publish`) is installed " +
			"by running it, the way `np package install` does: the platform creates what the manifest " +
			"says for install and records it (`resources`, `outputs`, `status`), moving the " +
			"installation to another version runs it again, and destroying removes what installing " +
			"created. The tasks the manifest names as hooks (`before_install`, `after_install`) run " +
			"on the machine that runs Terraform, from the commit the version pins: it needs `git`, " +
			"read access to the package's repository and `mise`, or `no_hooks`. A version that keeps " +
			"no manifest is installed exactly as before: one request, and nothing runs.",

		CreateContext: packageInstallationResourceCreate,
		ReadContext:   packageInstallationResourceRead,
		UpdateContext: packageInstallationResourceUpdate,
		DeleteContext: packageInstallationResourceDelete,

		Importer: &schema.ResourceImporter{
			StateContext: schema.ImportStatePassthroughContext,
		},

		CustomizeDiff: packageInstallationCustomizeDiff,

		Schema: map[string]*schema.Schema{
			"nrn": {
				Type:     schema.TypeString,
				Required: true,
				ForceNew: true,
				Description: "Where the package is installed: an NRN of the caller's organization (an " +
					"organization, account, namespace or application). Changing it installs again elsewhere.",
			},
			"package_id": {
				Type:     schema.TypeString,
				Required: true,
				ForceNew: true,
				Description: "The package to install: one visible to the organization — published for " +
					"every organization, or the organization's own. Changing it is another installation.",
			},
			"default_revision_id": {
				Type:     schema.TypeString,
				Optional: true,
				Computed: true,
				Description: "The revision new services under `visible_to` are born with. When omitted, the " +
					"package's default at install time is resolved and stored; the installation does " +
					"not follow the package's default afterwards. Must belong to the package and not be " +
					"deprecated. Changing it moves only new services.",
			},
			"visible_to": {
				Type:     schema.TypeList,
				Optional: true,
				Computed: true,
				Elem:     &schema.Schema{Type: schema.TypeString},
				Description: "Where inside the installing organization the package's specification is " +
					"usable: these NRNs and everything below them. Defaults to `[nrn]`. Every entry must " +
					"stay inside the installing organization.",
			},
			"default_version": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "Semver of `default_revision_id`.",
			},
			"created_by": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "Id of the user that installed the package.",
			},
			"meta": {
				Type:             schema.TypeString,
				Optional:         true,
				Computed:         true,
				ValidateFunc:     validation.StringIsJSON,
				DiffSuppressFunc: suppressEquivalentJSON,
				Description: "The package's own parameters where it is installed, as a JSON object " +
					"(`jsonencode({ time_zone = \"UTC\" })`): what the package reads them for is the " +
					"package's to say. Stored as given and never a secret, since whoever reads the " +
					"installation reads it. Omitted, the installation's parameters are left as they are.",
			},
			"imports":  packageRunImportsSchema("install"),
			"no_hooks": packageRunNoHooksSchema("installing, moving to another version and uninstalling"),
			"status":   packageRunStatusSchema("installation", "pending (installing started and did not finish), active, failed (a step of installing did not finish: `message` says why) or inactive. A pending or failed installation plans an update, which installs again."),
			"message": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "Why installing did not finish, as the platform or the package's task worded it. Empty when it finished.",
			},
			"resources": packageRunResourcesSchema("installing"),
			"outputs":   packageRunOutputsSchema("installing"),
		},
	}
}

// What an installation and a configuration share: both are a run of the
// package's manifest, with the same options and the same record.

func packageRunImportsSchema(command string) *schema.Schema {
	return &schema.Schema{
		Type:     schema.TypeMap,
		Optional: true,
		Elem:     &schema.Schema{Type: schema.TypeString},
		Description: "Components of the package's manifest to use as they are instead of creating " +
			"them on " + command + ": the component's name in the manifest, and the id of the one " +
			"that already exists. An imported component is recorded as `imported`, and removing " +
			"leaves it. Only for a version that keeps a manifest.",
	}
}

func packageRunNoHooksSchema(when string) *schema.Schema {
	return &schema.Schema{
		Type:     schema.TypeBool,
		Optional: true,
		Description: "Leave out what the package's own tasks (the hooks of its manifest) make, " +
			"when " + when + ": no task runs, so the machine that runs Terraform needs neither " +
			"`git` nor `mise`, and what a task made before is left in place. Defaults to `false`: " +
			"the tasks run. Only for a version that keeps a manifest.",
	}
}

func packageRunStatusSchema(what, values string) *schema.Schema {
	return &schema.Schema{
		Type:        schema.TypeString,
		Computed:    true,
		Description: "Where the " + what + " stands: " + values,
	}
}

func packageRunResourcesSchema(command string) *schema.Schema {
	text := func(description string) *schema.Schema {
		return &schema.Schema{Type: schema.TypeString, Computed: true, Description: description}
	}
	return &schema.Schema{
		Type:     schema.TypeList,
		Computed: true,
		Description: "What " + command + " created or adopted, one entry per component of the " +
			"package's manifest and per task of its hooks. The package owns them: declare none of " +
			"them as a resource of its own. Empty for a version that keeps no manifest.",
		Elem: &schema.Resource{
			Schema: map[string]*schema.Schema{
				"name":          text("The component's name in the manifest, or the task's."),
				"resource_type": text("The component's resource type (`provider`, `notification_channel`, ...), or `hook` for what a task made."),
				"id":            text("Its id, where its resource type lives."),
				"ref":           text("The name other components know it by: `<resource_type>/<name>`."),
				"origin":        text("`created` (made by this run and removed with it) or `imported` (it was already there, and removing leaves it)."),
				"version":       text("The version of the package that made it: the one that says how it is removed."),
			},
		},
	}
}

func packageRunOutputsSchema(command string) *schema.Schema {
	return &schema.Schema{
		Type:     schema.TypeMap,
		Computed: true,
		Elem:     &schema.Schema{Type: schema.TypeString},
		Description: "What the package's own tasks answered while " + command + ", by the names " +
			"the package chose. A value that is not text is its JSON. Never a secret.",
	}
}

// packageRunPlansAgain marks what a run records as known after apply: the run
// the plan leads to rewrites them, and what reads them (an output a task
// answered, the version a place is configured with) must wait for it.
func packageRunPlansAgain(d *schema.ResourceDiff, keys ...string) error {
	for _, key := range append([]string{"status", "message", "resources", "outputs"}, keys...) {
		if err := d.SetNewComputed(key); err != nil {
			return err
		}
	}
	return nil
}

// packageJSONChanges says whether a JSON attribute is planned to change: the
// same document written another way is no change, as its diff says.
func packageJSONChanges(d *schema.ResourceDiff, key string) bool {
	before, after := d.GetChange(key)
	return before != after && !suppressEquivalentJSON(key, before.(string), after.(string), nil)
}

// packageRunUnfinished says a run did not end: the record says pending or
// failed, so applying runs it again.
func packageRunUnfinished(status string) bool {
	return status == "pending" || status == "failed"
}

// packageInstallationCustomizeDiff plans the run an update leads to. Moving
// the default revision changes `default_version`, and anything installing
// again rewrites is known after apply. An installation whose last run did not
// end plans an update of its own: applying installs again.
func packageInstallationCustomizeDiff(_ context.Context, d *schema.ResourceDiff, m interface{}) error {
	if d.Id() == "" {
		return nil
	}
	if d.HasChange("default_revision_id") {
		return packageRunPlansAgain(d, "default_version")
	}
	if packageJSONChanges(d, "meta") || d.HasChanges("imports", "no_hooks") {
		return packageRunPlansAgain(d)
	}
	status, _ := d.Get("status").(string)
	if !packageRunUnfinished(status) {
		return nil
	}
	// Only a version that keeps a manifest has a run to do again: one that
	// keeps none would plan this update forever.
	revision, _ := packageRevisionToRun(m.(NullOps), d.Get("package_id").(string), d.Get("default_revision_id").(string))
	if revision == nil {
		return nil
	}
	return packageRunPlansAgain(d)
}

func stringList(raw interface{}) []string {
	var out []string
	for _, entry := range raw.([]interface{}) {
		out = append(out, entry.(string))
	}
	return out
}

// packageRevisionToRun answers the revision when installing it, or configuring
// a place with it, is a run of the manifest it keeps; nil when it keeps none,
// and the installation is then written as it always was. An omitted revision
// is the package's default, or its latest: what the API resolves it to.
func packageRevisionToRun(nullOps NullOps, packageID, revisionID string) (*PackageRevision, error) {
	if revisionID == "" {
		pkg, err := nullOps.GetPackage(packageID)
		if err != nil {
			return nil, err
		}
		if revisionID = pkg.DefaultRevisionID; revisionID == "" {
			revisionID = pkg.LatestRevisionID
		}
		if revisionID == "" {
			return nil, nil
		}
	}
	revision, err := nullOps.GetPackageRevision(packageID, revisionID)
	if err != nil || !revision.KeepsManifest() {
		return nil, err
	}
	return revision, nil
}

// packageRunSlug is the slug a run is asked with. A run finds its package by
// the slug visible at the nrn, so the package the resource names must be that
// one: otherwise the run would be of another package.
func packageRunSlug(nullOps NullOps, packageID, nrn string) (string, error) {
	pkg, err := nullOps.GetPackage(packageID)
	if err != nil {
		return "", err
	}
	visible, err := nullOps.FindVisiblePackage(nrn, pkg.Slug)
	if err != nil {
		return "", err
	}
	if visible.ID != packageID {
		return "", fmt.Errorf("the package %s visible at %s is %s, not %s: a package is run by its slug, and that slug names another package there", pkg.Slug, nrn, visible.ID, packageID)
	}
	return pkg.Slug, nil
}

// packageRunOptions adds how a run is asked to run: what it takes as it is,
// and whether the package's tasks are left out.
func packageRunOptions(d *schema.ResourceData, body map[string]any) map[string]any {
	if imports := d.Get("imports").(map[string]interface{}); len(imports) > 0 {
		body["imports"] = imports
	}
	if d.Get("no_hooks").(bool) {
		body["no_hooks"] = true
	}
	return body
}

// packageRunLeft words what a run says it could not remove, each with its id:
// the only place the operator is told what is still there.
func packageRunLeft(result map[string]any) string {
	left, _ := result["left"].([]any)
	text := ""
	for _, entry := range left {
		if one, ok := entry.(map[string]any); ok {
			text += fmt.Sprintf("\n  %v %v (%v), of %v", one["resource_type"], one["name"], one["id"], one["of"])
		}
	}
	if text == "" {
		return ""
	}
	return "\nStill there:" + text
}

// unreadManifestWarning is what an installation written the plain way says
// when its version could not be read: nothing was run, and the operator must
// know it may have had something to run.
func unreadManifestWarning(err error, did string) diag.Diagnostic {
	return diag.Diagnostic{
		Severity: diag.Warning,
		Summary:  "The package's version could not be read, so nothing was run",
		Detail: fmt.Sprintf("%s, and whether its version keeps a manifest could not be read: %v. "+
			"If it keeps one, what the package creates on install was neither created nor removed.", did, err),
	}
}

func packageInstallationResourceCreate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	nullOps := m.(NullOps)

	revision, readErr := packageRevisionToRun(nullOps, d.Get("package_id").(string), d.Get("default_revision_id").(string))
	if revision != nil {
		// What the configuration says, before the run's answer is set over it.
		raw, visible := d.GetOk("visible_to")
		diags := packageInstallationRun(ctx, d, nullOps, revision.Version)
		if diags.HasError() || !visible {
			return diags
		}
		// A run installs at the nrn and says nothing of visibility.
		installation, err := nullOps.PatchPackageInstallation(d.Id(), &PackageInstallationPatch{VisibleTo: stringList(raw)})
		if err != nil {
			return append(diags, diag.FromErr(err)...)
		}
		return append(diags, setPackageInstallation(d, installation)...)
	}

	body := &PackageInstallationCreate{
		Nrn:               d.Get("nrn").(string),
		PackageID:         d.Get("package_id").(string),
		DefaultRevisionID: d.Get("default_revision_id").(string),
		Meta:              json.RawMessage(configuredString(d, "meta")),
	}
	if raw, ok := d.GetOk("visible_to"); ok {
		body.VisibleTo = stringList(raw)
	}

	installation, err := nullOps.CreatePackageInstallation(body)
	if err != nil {
		return diag.FromErr(err)
	}
	d.SetId(installation.ID)

	diags := setPackageInstallation(d, installation)
	if readErr != nil {
		diags = append(diags, unreadManifestWarning(readErr, "The installation was recorded"))
	}
	return diags
}

// packageInstallationRun installs by running the manifest the version keeps:
// the platform creates the installation, or moves it to the version, places
// what the manifest creates on install, runs its hooks through this machine
// and records it all. What the run left is read back whether it ended or not.
func packageInstallationRun(ctx context.Context, d *schema.ResourceData, nullOps NullOps, version string) diag.Diagnostics {
	nrn := d.Get("nrn").(string)
	slug, err := packageRunSlug(nullOps, d.Get("package_id").(string), nrn)
	if err != nil {
		return diag.FromErr(err)
	}
	body := packageRunOptions(d, map[string]any{"nrn": nrn, "slug": slug, "version": version})
	if meta := configuredString(d, "meta"); meta != "" {
		body["meta"] = json.RawMessage(meta)
	}

	result, runErr := nullOps.RunPackageCommand(ctx, PACKAGE_INSTALL_PATH, body)
	if id, _ := result["installation_id"].(string); id != "" {
		d.SetId(id)
	}
	if d.Id() == "" {
		if runErr == nil {
			runErr = errors.New("the run ended and answered no installation")
		}
		return diag.Errorf("installing %s %s at %s: %v", slug, version, nrn, runErr)
	}

	var diags diag.Diagnostics
	if runErr != nil {
		// The installation is there, recorded as failed with what it placed.
		diags = diag.Errorf("installing %s %s at %s: %v", slug, version, nrn, runErr)
	}
	installation, err := nullOps.GetPackageInstallation(d.Id())
	if err != nil {
		return append(diags, diag.FromErr(err)...)
	}
	return append(diags, setPackageInstallation(d, installation)...)
}

func packageInstallationResourceRead(_ context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	nullOps := m.(NullOps)

	installation, err := nullOps.GetPackageInstallation(d.Id())
	if errors.Is(err, errPackageInstallationNotFound) {
		d.SetId("")
		return nil
	}
	if err != nil {
		return diag.FromErr(err)
	}
	return setPackageInstallation(d, installation)
}

func packageInstallationResourceUpdate(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	nullOps := m.(NullOps)

	// What a run would carry out: a move to another version, other parameters,
	// other options, or a run that did not end. Visibility alone is no run.
	var revision *PackageRevision
	var readErr error
	before, _ := d.GetChange("status")
	if packageRunUnfinished(before.(string)) || d.HasChanges("default_revision_id", "meta", "imports", "no_hooks") {
		revision, readErr = packageRevisionToRun(nullOps, d.Get("package_id").(string), d.Get("default_revision_id").(string))
	}

	// What the configuration says is read before any answer is set over it.
	patch, patches := &PackageInstallationPatch{}, false
	if d.HasChange("visible_to") {
		patch.VisibleTo, patches = stringList(d.Get("visible_to")), true
	}
	// A version that keeps a manifest is moved by its run, which knows the
	// version it moves from, and takes its parameters there.
	if revision == nil && d.HasChange("default_revision_id") {
		patch.DefaultRevisionID, patches = d.Get("default_revision_id").(string), true
	}
	if revision == nil && d.HasChange("meta") {
		patch.Meta, patches = json.RawMessage(d.Get("meta").(string)), true
	}

	var diags diag.Diagnostics
	if revision != nil {
		diags = packageInstallationRun(ctx, d, nullOps, revision.Version)
	}
	if patches && !diags.HasError() {
		installation, err := nullOps.PatchPackageInstallation(d.Id(), patch)
		if err != nil {
			diags = append(diags, diag.FromErr(err)...)
		} else {
			diags = append(diags, setPackageInstallation(d, installation)...)
		}
	}
	if readErr != nil {
		diags = append(diags, unreadManifestWarning(readErr, "The installation was updated"))
	}
	if diags.HasError() {
		// What was asked is not what is there: the next plan reads it again.
		d.Partial(true)
	}
	return diags
}

func packageInstallationResourceDelete(ctx context.Context, d *schema.ResourceData, m interface{}) diag.Diagnostics {
	nullOps := m.(NullOps)

	revision, readErr := packageRevisionToRun(nullOps, d.Get("package_id").(string), d.Get("default_revision_id").(string))
	if revision != nil {
		nrn := d.Get("nrn").(string)
		slug, err := packageRunSlug(nullOps, d.Get("package_id").(string), nrn)
		if err != nil {
			return diag.FromErr(err)
		}
		// Uninstalling is a run too: what installing created is removed, the
		// last created first, and the package's tasks are told to remove theirs.
		body := map[string]any{"nrn": nrn, "slug": slug}
		if d.Get("no_hooks").(bool) {
			body["no_hooks"] = true
		}
		if result, err := nullOps.RunPackageCommand(ctx, PACKAGE_UNINSTALL_PATH, body); err != nil {
			return diag.Errorf("uninstalling %s at %s: %v%s", slug, nrn, err, packageRunLeft(result))
		}
		d.SetId("")
		return nil
	}

	if err := nullOps.DeletePackageInstallation(d.Id()); err != nil {
		return diag.FromErr(err)
	}
	d.SetId("")
	if readErr != nil {
		return diag.Diagnostics{unreadManifestWarning(readErr, "The installation was deleted")}
	}
	return nil
}

// packageRunOutputs is what the package's tasks answered, as text: a value
// that is not text is its JSON.
func packageRunOutputs(outputs map[string]any) map[string]interface{} {
	out := map[string]interface{}{}
	for key, value := range outputs {
		if text, ok := value.(string); ok {
			out[key] = text
			continue
		}
		encoded, _ := json.Marshal(value)
		out[key] = string(encoded)
	}
	return out
}

// packageRunResources is what a run recorded, as the schema lists it.
func packageRunResources(resources []PackageRecordedResource) []interface{} {
	out := make([]interface{}, 0, len(resources))
	for _, one := range resources {
		out = append(out, map[string]interface{}{
			"name":          one.Name,
			"resource_type": one.ResourceType,
			"id":            one.ID,
			"ref":           one.Ref,
			"origin":        one.Origin,
			"version":       one.Version,
		})
	}
	return out
}

func setPackageInstallation(d *schema.ResourceData, installation *PackageInstallation) diag.Diagnostics {
	fields := map[string]interface{}{
		"nrn":                 installation.Nrn,
		"package_id":          installation.PackageID,
		"default_revision_id": installation.DefaultRevisionID,
		"default_version":     installation.DefaultVersion,
		"visible_to":          installation.VisibleTo,
		"created_by":          installation.CreatedBy,
		"meta":                packageMetaText(installation.Meta),
		"status":              installation.Status,
		"message":             installation.Message,
		"resources":           packageRunResources(installation.Resources),
		"outputs":             packageRunOutputs(installation.Outputs),
	}
	for key, value := range fields {
		if err := d.Set(key, value); err != nil {
			return diag.FromErr(err)
		}
	}
	return nil
}

// packageMetaText is the installation's parameters as the attribute holds
// them: the JSON object the API answered, and nothing when it has none.
func packageMetaText(meta json.RawMessage) string {
	if text := string(meta); text != "null" {
		return text
	}
	return ""
}
