package nullplatform

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// A refused status change after the create keeps the new account in state and
// names what failed, with the API's message.
func TestAccountCreate_StatusChangeRefusedKeepsTheAccount(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":7,"name":"billing","organization_id":42,"status":"active"}`))
		case http.MethodPatch:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"not allowed to change the status"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	client := newTestClient(server)
	client.cachedOrgID = "42"

	d := schema.TestResourceDataRaw(t, resourceAccount().Schema, map[string]any{
		"name": "billing", "repository_prefix": "acme", "repository_provider": "github", "status": "inactive",
	})
	err := AccountCreate(d, client)
	if err == nil || !strings.Contains(err.Error(), "was created but setting its status to inactive failed") || !strings.Contains(err.Error(), "not allowed to change the status") {
		t.Fatalf("got error %v, want the failed status change with the API message", err)
	}
	if d.Id() != "7" {
		t.Errorf("the created account should stay in state, got id %q", d.Id())
	}
}
