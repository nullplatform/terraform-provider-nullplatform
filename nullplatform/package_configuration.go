package nullplatform

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

const PACKAGE_CONFIGURATION_PATH = "/package_configurations"

// errPackageConfigurationNotFound is a GET answered 404: the place stopped
// being configured. Read drops it from state so the next plan offers to
// configure it again.
var errPackageConfigurationNotFound = errors.New("package configuration not found")

// PackageConfiguration is a place a package was configured for: an NRN and
// its dimensions, with what configuring created there. It is written by a run
// (RunPackageCommand, PACKAGE_CONFIGURE_PATH) and only read here.
type PackageConfiguration struct {
	ID             string                    `json:"id,omitempty"`
	PackageID      string                    `json:"package_id,omitempty"`
	InstallationID string                    `json:"installation_id,omitempty"`
	Nrn            string                    `json:"nrn,omitempty"`
	Dimensions     map[string]string         `json:"dimensions,omitempty"`
	Status         string                    `json:"status,omitempty"`
	Message        string                    `json:"message,omitempty"`
	Version        string                    `json:"version,omitempty"`
	Resources      []PackageRecordedResource `json:"resources,omitempty"`
	Outputs        map[string]any            `json:"outputs,omitempty"`
}

func (c *NullClient) GetPackageConfiguration(id string) (*PackageConfiguration, error) {
	res, err := c.MakeRequest("GET", fmt.Sprintf("%s/%s", PACKAGE_CONFIGURATION_PATH, id), nil)
	if err != nil {
		return nil, fmt.Errorf("error making GET request: %v", err)
	}
	defer res.Body.Close()

	if res.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %s", errPackageConfigurationNotFound, id)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, fmt.Errorf("error reading response body: %v", err)
	}
	if res.StatusCode != http.StatusOK {
		var refused ErrorResponse
		if err := json.Unmarshal(body, &refused); err == nil && refused.Message != "" {
			return nil, fmt.Errorf("API error getting package configuration: %s", refused.Message)
		}
		return nil, fmt.Errorf("error getting package configuration, got status code: %d, body: %s", res.StatusCode, string(body))
	}
	configuration := &PackageConfiguration{}
	if err := json.Unmarshal(body, configuration); err != nil {
		return nil, fmt.Errorf("error decoding package configuration: %v", err)
	}
	return configuration, nil
}
