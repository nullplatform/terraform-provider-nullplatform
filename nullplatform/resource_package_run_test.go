package nullplatform

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// scriptedPackageOps answers the reads a run is prepared with, the run and the
// reads after it as one test says: the arms the fake platform cannot reach,
// because the API never answers so, asserted as contract.
type scriptedPackageOps struct {
	NullOps
	pkg             *Package
	visible         *Package
	visibleErr      error
	revision        *PackageRevision
	result          map[string]any
	installationErr error
	patchErr        error
	configuration   error
	asked           []string
}

func (o *scriptedPackageOps) GetPackage(string) (*Package, error) { return o.pkg, nil }

func (o *scriptedPackageOps) FindVisiblePackage(string, string) (*Package, error) {
	return o.visible, o.visibleErr
}

func (o *scriptedPackageOps) GetPackageRevision(_, revisionID string) (*PackageRevision, error) {
	o.asked = append(o.asked, revisionID)
	return o.revision, nil
}

func (o *scriptedPackageOps) RunPackageCommand(context.Context, string, map[string]any) (map[string]any, error) {
	return o.result, nil
}

func (o *scriptedPackageOps) GetPackageInstallation(string) (*PackageInstallation, error) {
	return &PackageInstallation{ID: "inst-1"}, o.installationErr
}

func (o *scriptedPackageOps) PatchPackageInstallation(string, *PackageInstallationPatch) (*PackageInstallation, error) {
	return nil, o.patchErr
}

func (o *scriptedPackageOps) GetPackageConfiguration(string) (*PackageConfiguration, error) {
	return nil, o.configuration
}

func scriptedOps() *scriptedPackageOps {
	return &scriptedPackageOps{
		pkg:      &Package{ID: "pkg-1", Slug: "feature-flags", DefaultRevisionID: "rev-2"},
		visible:  &Package{ID: "pkg-1", Slug: "feature-flags"},
		revision: &PackageRevision{ID: "rev-2", Version: "0.2.0", Manifest: []byte(`{"slug":"feature-flags"}`)},
		result:   map[string]any{"installation_id": "inst-1", "configuration_id": "conf-1"},
	}
}

func installationData(t *testing.T, extra map[string]interface{}) *schema.ResourceData {
	t.Helper()
	raw := map[string]interface{}{"nrn": "organization=1:account=2", "package_id": "pkg-1"}
	for key, value := range extra {
		raw[key] = value
	}
	return schema.TestResourceDataRaw(t, resourcePackageInstallation().Schema, raw)
}

func configurationData(t *testing.T) *schema.ResourceData {
	t.Helper()
	return schema.TestResourceDataRaw(t, resourcePackageConfiguration().Schema, map[string]interface{}{
		"nrn": "organization=1:account=2:namespace=3", "package_id": "pkg-1",
	})
}

// A package with no default revision is installed on its latest, the way the
// API resolves an omitted revision; one with no revision at all has nothing to
// run, and the plain create says what is wrong with it.
func TestPackageRevisionToRun_AnOmittedRevisionIsTheDefaultElseTheLatest(t *testing.T) {
	ops := scriptedOps()
	ops.pkg = &Package{ID: "pkg-1", LatestRevisionID: "rev-9"}
	if revision, err := packageRevisionToRun(ops, "pkg-1", ""); err != nil || revision == nil || ops.asked[0] != "rev-9" {
		t.Errorf("revision = %v, err = %v, asked for %v: want the latest", revision, err, ops.asked)
	}

	ops = scriptedOps()
	ops.pkg = &Package{ID: "pkg-1"}
	if revision, err := packageRevisionToRun(ops, "pkg-1", ""); err != nil || revision != nil || len(ops.asked) != 0 {
		t.Errorf("revision = %v, err = %v, asked for %v: want nothing to run", revision, err, ops.asked)
	}
}

// A run is asked by slug. When the slug names another package at the nrn than
// the one the resource names, nothing is asked to run.
func TestPackageInstallation_ASlugThatNamesAnotherPackageThereIsRefused(t *testing.T) {
	ops := scriptedOps()
	ops.visible = &Package{ID: "pkg-7", Slug: "feature-flags"}
	d := installationData(t, nil)

	diags := packageInstallationResourceCreate(context.Background(), d, ops)
	want := "the package feature-flags visible at organization=1:account=2 is pkg-7, not pkg-1: a package is run by its slug, and that slug names another package there"
	if !diags.HasError() || diags[0].Summary != want {
		t.Fatalf("diags = %v", diags)
	}
	if d.Id() != "" {
		t.Errorf("an installation %q was kept", d.Id())
	}

	d.SetId("inst-1")
	ops.visible, ops.visibleErr = nil, errors.New("no package with slug feature-flags is visible at organization=1:account=2")
	if diags := packageInstallationResourceDelete(context.Background(), d, ops); !diags.HasError() || !strings.Contains(diags[0].Summary, "no package with slug") {
		t.Errorf("delete diags = %v", diags)
	}
	if d.Id() != "inst-1" {
		t.Error("the installation left the state without being uninstalled")
	}
}

func TestPackageInstallation_ARunThatAnswersNoInstallationIsAnError(t *testing.T) {
	ops := scriptedOps()
	ops.result = map[string]any{}
	d := installationData(t, nil)

	diags := packageInstallationResourceCreate(context.Background(), d, ops)
	if !diags.HasError() || diags[0].Summary != "installing feature-flags 0.2.0 at organization=1:account=2: the run ended and answered no installation" {
		t.Fatalf("diags = %v", diags)
	}
}

// The installation exists as soon as the run answers it: a read or a patch
// that fails after it is an error, and the installation stays in the state.
func TestPackageInstallation_AFailureAfterTheRunKeepsTheInstallation(t *testing.T) {
	ops := scriptedOps()
	ops.installationErr = errors.New("error getting package installation, got status code: 502, body: upstream down")
	d := installationData(t, nil)
	if diags := packageInstallationResourceCreate(context.Background(), d, ops); !diags.HasError() || !strings.Contains(diags[0].Summary, "502") {
		t.Fatalf("diags = %v", diags)
	}
	if d.Id() != "inst-1" {
		t.Errorf("id = %q, want the installation the run made", d.Id())
	}

	ops = scriptedOps()
	ops.patchErr = errors.New("API error updating package installation: visible_to must stay inside the installing organization")
	d = installationData(t, map[string]interface{}{"visible_to": []interface{}{"organization=9"}})
	if diags := packageInstallationResourceCreate(context.Background(), d, ops); !diags.HasError() || !strings.Contains(diags[0].Summary, "must stay inside") {
		t.Fatalf("diags = %v", diags)
	}
	if d.Id() != "inst-1" {
		t.Errorf("id = %q, want the installation the run made", d.Id())
	}
}

func TestPackageConfiguration_ARunThatAnswersNoPlaceIsAnError(t *testing.T) {
	ops := scriptedOps()
	ops.result = map[string]any{}
	d := configurationData(t)

	diags := packageConfigurationResourceCreate(context.Background(), d, ops)
	if !diags.HasError() || diags[0].Summary != "configuring feature-flags at organization=1:account=2:namespace=3: the run ended and answered no configuration" {
		t.Fatalf("diags = %v", diags)
	}
}

func TestPackageConfiguration_AReadThatFailsIsAnErrorAndKeepsThePlace(t *testing.T) {
	ops := scriptedOps()
	ops.configuration = errors.New("error getting package configuration, got status code: 502, body: upstream down")
	d := configurationData(t)

	if diags := packageConfigurationResourceCreate(context.Background(), d, ops); !diags.HasError() || !strings.Contains(diags[0].Summary, "502") {
		t.Fatalf("diags = %v", diags)
	}
	if d.Id() != "conf-1" {
		t.Errorf("id = %q, want the place the run recorded", d.Id())
	}
}

func TestPackageConfiguration_ASlugThatNamesNoPackageThereIsNotRemoved(t *testing.T) {
	ops := scriptedOps()
	ops.visible, ops.visibleErr = nil, errors.New("no package with slug feature-flags is visible at organization=1:account=2:namespace=3")
	d := configurationData(t)
	d.SetId("conf-1")

	if diags := packageConfigurationResourceDelete(context.Background(), d, ops); !diags.HasError() || !strings.Contains(diags[0].Summary, "no package with slug") {
		t.Fatalf("diags = %v", diags)
	}
	if d.Id() != "conf-1" {
		t.Error("the place left the state without being removed")
	}
}

// What a task answered is text in the state: a value that is not text is its
// JSON, so nothing is lost.
func TestPackageRunOutputs_AValueThatIsNotTextIsItsJSON(t *testing.T) {
	got := packageRunOutputs(map[string]any{"bucket": "acme-state", "replicas": float64(3), "zones": []any{"a", "b"}})
	if got["bucket"] != "acme-state" || got["replicas"] != "3" || got["zones"] != `["a","b"]` {
		t.Errorf("outputs = %v", got)
	}
}

// An installation with no parameters answers meta as null: the attribute is
// empty, never the text "null".
func TestPackageInstallationClient_NullMetaIsNoParameters(t *testing.T) {
	client, _, _ := installationAPI(t, http.StatusOK, `{"id":"inst-1","meta":null,"status":"active","message":null,"resources":null,"outputs":null}`)

	installation, err := client.GetPackageInstallation("inst-1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if text := packageMetaText(installation.Meta); text != "" {
		t.Errorf("meta = %q, want none", text)
	}
	if installation.Status != "active" || installation.Message != "" || len(installation.Resources) != 0 {
		t.Errorf("decoded %+v", installation)
	}
}

func TestPackageConfigurationClient_ReadsThePlaceAndItsRefusals(t *testing.T) {
	client, seen, _ := installationAPI(t, http.StatusOK, `{"id":"conf-1","package_id":"pkg-1","installation_id":"inst-1","nrn":"organization=1:account=2","dimensions":{"environment":"production"},"status":"active","message":null,"version":"0.2.0","resources":[{"name":"settings","resource_type":"provider","id":"p-1","ref":"provider/settings","origin":"created","version":"0.2.0","outputs":null}],"outputs":{"bucket":"acme"}}`)
	configuration, err := client.GetPackageConfiguration("conf-1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if seen.Method != http.MethodGet || seen.URL.Path != PACKAGE_CONFIGURATION_PATH+"/conf-1" {
		t.Errorf("request = %s %s", seen.Method, seen.URL.Path)
	}
	if configuration.Dimensions["environment"] != "production" || configuration.Resources[0].Ref != "provider/settings" || configuration.Outputs["bucket"] != "acme" {
		t.Errorf("decoded %+v", configuration)
	}

	client, _, _ = installationAPI(t, http.StatusNotFound, `{"message":"not found"}`)
	if _, err := client.GetPackageConfiguration("conf-1"); !errors.Is(err, errPackageConfigurationNotFound) {
		t.Errorf("404: err = %v", err)
	}
	client, _, _ = installationAPI(t, http.StatusForbidden, `{"message":"Forbidden: missing package_configuration:read"}`)
	if _, err := client.GetPackageConfiguration("conf-1"); err == nil || err.Error() != "API error getting package configuration: Forbidden: missing package_configuration:read" {
		t.Errorf("403: err = %v", err)
	}
	client, _, _ = installationAPI(t, http.StatusBadGateway, `upstream down`)
	if _, err := client.GetPackageConfiguration("conf-1"); err == nil || !strings.Contains(err.Error(), "got status code: 502, body: upstream down") {
		t.Errorf("502: err = %v", err)
	}
	client, _, _ = installationAPI(t, http.StatusOK, `<html>`)
	if _, err := client.GetPackageConfiguration("conf-1"); err == nil || !strings.Contains(err.Error(), "error decoding package configuration") {
		t.Errorf("not JSON: err = %v", err)
	}
	if _, err := unreachableClient().GetPackageConfiguration("conf-1"); err == nil || !strings.Contains(err.Error(), "error making GET request") {
		t.Errorf("unreachable: err = %v", err)
	}
	if _, err := truncatedAPI(t, http.StatusOK).GetPackageConfiguration("conf-1"); err == nil || !strings.Contains(err.Error(), "error reading response body") {
		t.Errorf("truncated: err = %v", err)
	}
}

// A git that fails and says nothing leaves how it ended.
func TestFetchPackageSource_AGitThatFailsSilentlySaysHowItEnded(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	_, err := fetchPackageSource(context.Background(), "https://example.com/repo.git", "abc123", "")
	if err == nil || err.Error() != "https://example.com/repo.git at abc123 could not be fetched: exit status 3" {
		t.Fatalf("err = %v", err)
	}
}
