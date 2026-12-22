package nullplatform

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
)

// The key exchange and the call it authorizes both name the provider; a build
// that is not a release says "dev" where the version goes.
func TestUserAgent_OnEveryRequest(t *testing.T) {
	got := map[string]string{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got[r.URL.Path] = r.UserAgent()
		_, _ = w.Write([]byte(`{"access_token":"issued-token"}`))
	}))
	defer server.Close()

	client := newTestClient(server)
	client.Token = Token{}
	res, err := client.MakeRequest(http.MethodGet, "/account/1", nil)
	if err != nil {
		t.Fatalf("GET /account/1: %v", err)
	}
	res.Body.Close()

	want := "terraform-provider-nullplatform/dev (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
	for _, path := range []string{TOKEN_PATH, "/account/1"} {
		if got[path] != want {
			t.Errorf("%s: User-Agent = %q, want %q", path, got[path], want)
		}
	}
}

func TestUserAgent_ReleasedVersion(t *testing.T) {
	previous := ProviderVersion
	t.Cleanup(func() { ProviderVersion = previous })
	ProviderVersion = "1.2.3"

	if got, want := userAgent(), "terraform-provider-nullplatform/1.2.3 ("+runtime.GOOS+"/"+runtime.GOARCH+")"; got != want {
		t.Errorf("userAgent() = %q, want %q", got, want)
	}
}
