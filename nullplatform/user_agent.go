package nullplatform

import (
	"fmt"
	"runtime"
)

// ProviderVersion is the version the provider gives the API. main sets it to
// the released version; any other build keeps "dev".
var ProviderVersion = "dev"

// userAgent identifies the provider on every request it sends, so the API can
// tell its calls from those of any other client.
func userAgent() string {
	return fmt.Sprintf("terraform-provider-nullplatform/%s (%s/%s)", ProviderVersion, runtime.GOOS, runtime.GOARCH)
}
