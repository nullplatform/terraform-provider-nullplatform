package nullplatform

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A specification with more action specifications than the listing's default
// page (30) is read whole, for both service and link specifications.
func TestListActionSpecifications_WalksEveryPage(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		list func(c *NullClient) ([]*ActionSpecification, error)
	}{
		{"service", "/service_specification/spec-1/action_specification", func(c *NullClient) ([]*ActionSpecification, error) { return c.ListActionSpecifications("spec-1") }},
		{"link", "/link_specification/spec-1/action_specification", func(c *NullClient) ([]*ActionSpecification, error) { return c.ListLinkActionSpecifications("spec-1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func(size int) { listPageSize = size }(listPageSize)
			listPageSize = 25

			items := []any{}
			for i := 0; i < 64; i++ {
				items = append(items, ActionSpecification{Id: fmt.Sprintf("action-%d", i), Name: fmt.Sprintf("action %d", i)})
			}
			var requests []string
			server := pagedListServer(t, tc.path, items, nil, &requests)
			defer server.Close()

			specs, err := tc.list(newTestClient(server))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(specs) != 64 {
				t.Errorf("got %d action specifications, want 64", len(specs))
			}
			if len(requests) != 3 {
				t.Errorf("got %d listing requests, want 3 pages of 25: %v", len(requests), requests)
			}
		})
	}
}

// A listing error carries the API's message.
func TestListActionSpecifications_ErrorCarriesTheAPIMessage(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"forbidden by policy","code":"AUTHZ.FORBIDDEN"}`))
	}))
	defer server.Close()

	_, err := newTestClient(server).ListActionSpecifications("spec-1")
	if err == nil || !strings.Contains(err.Error(), "forbidden by policy") || !strings.Contains(err.Error(), "AUTHZ.FORBIDDEN") {
		t.Fatalf("got error %v, want the API message", err)
	}
}
