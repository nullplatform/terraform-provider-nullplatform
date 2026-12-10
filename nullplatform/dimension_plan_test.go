package nullplatform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// The API does not rename a dimension (only status and order change): a new
// name is refused at plan time, and nothing is replaced.
func TestDimensionPlan_RenameIsRefused(t *testing.T) {
	state := &terraform.InstanceState{ID: "7", Attributes: map[string]string{
		"id": "7", "name": "region", "nrn": "organization=1:account=2", "slug": "region", "status": "active",
	}}
	_, err := resourceDimension().Diff(context.Background(), state, terraform.NewResourceConfigRaw(map[string]any{
		"name": "country", "nrn": "organization=1:account=2",
	}), nil)
	if err == nil || !strings.Contains(err.Error(), "cannot be renamed") {
		t.Fatalf("a new name should be refused at plan time, got %v", err)
	}
}

// Without a new name the dimension plans normally.
func TestDimensionPlan_SameNamePlansNothing(t *testing.T) {
	state := &terraform.InstanceState{ID: "7", Attributes: map[string]string{
		"id": "7", "name": "region", "nrn": "organization=1:account=2", "slug": "region", "status": "active",
	}}
	diff, err := resourceDimension().Diff(context.Background(), state, terraform.NewResourceConfigRaw(map[string]any{
		"name": "region", "nrn": "organization=1:account=2",
	}), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if diff != nil && len(diff.Attributes) > 0 {
		t.Fatalf("expected no diff, got %v", diff.Attributes)
	}
}

// The API requires order on create: a dimension without one is created with 0
// instead of being refused as missing a parameter.
func TestCreateDimension_SendsOrderWhenZero(t *testing.T) {
	var body map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["order"]; !ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message":"A required parameter is missing","code":"ROUTES_HELPER.MISSING_PARAMETER"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":7,"name":"region","nrn":"organization=1:account=2","order":0}`))
	}))
	defer server.Close()

	created, err := newTestClient(server).CreateDimension(&Dimension{Name: "region", NRN: "organization=1:account=2"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if created.ID != 7 {
		t.Errorf("got id %d, want 7", created.ID)
	}
	if body["order"] != float64(0) || body["name"] != "region" || body["nrn"] != "organization=1:account=2" {
		t.Errorf("got body %v, want name, nrn and order 0", body)
	}
}
