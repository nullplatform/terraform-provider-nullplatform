package nullplatform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The users API registers PUT /user/:id only: an update sent as PATCH is
// answered as an unknown route.
func TestUpdateUser_SendsPut(t *testing.T) {
	var method string
	var body map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/42" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		method = r.Method
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Route PATCH:/user/42 not found"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	err := newTestClient(server).UpdateUser("42", &User{FirstName: "Ada", LastName: "Lovelace"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if method != http.MethodPut {
		t.Errorf("got method %s, want PUT", method)
	}
	if body["first_name"] != "Ada" || body["last_name"] != "Lovelace" {
		t.Errorf("got body %v, want the user's names", body)
	}
}

// A refused update carries the API's response body.
func TestUpdateUser_ErrorCarriesTheResponseBody(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"first_name is too long"}`))
	}))
	defer server.Close()

	err := newTestClient(server).UpdateUser("42", &User{FirstName: "x"})
	if err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "first_name is too long") {
		t.Fatalf("got error %v, want the status and the API message", err)
	}
}
