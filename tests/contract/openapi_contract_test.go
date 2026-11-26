package contract_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenAPIClientRoutesDeclareBearerSecurityAndErrors(t *testing.T) {
	path := filepath.Join("..", "..", "specs", "001-smartcar-broker", "contracts", "openapi.yaml")
	document, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	spec := string(document)
	routes := []struct {
		path      string
		operation string
		errors    []string
	}{
		{"/api/v1/vehicles:", "listManagedVehicles", []string{"'401'", "'503'"}},
		{"/api/v1/vehicles/{vehicleId}/raw:", "getRawNotification", []string{"'401'", "'404'", "'503'"}},
		{"/api/v1/vehicles/{vehicleId}/evcc:", "getEvccProjection", []string{"'401'", "'404'", "'503'"}},
	}
	for _, route := range routes {
		start := strings.Index(spec, route.path)
		if start < 0 {
			t.Errorf("OpenAPI path %s is missing", route.path)
			continue
		}
		end := strings.Index(spec[start+len(route.path):], "\n  /")
		if end < 0 {
			end = len(spec)
		} else {
			end += start + len(route.path)
		}
		section := spec[start:end]
		if !strings.Contains(section, "operationId: "+route.operation) {
			t.Errorf("%s does not declare operation %s", route.path, route.operation)
		}
		if !strings.Contains(section, "security: [{appToken: []}]") {
			t.Errorf("%s is missing app-token bearer security", route.path)
		}
		for _, status := range route.errors {
			if !strings.Contains(section, status+":") {
				t.Errorf("%s is missing response %s", route.path, status)
			}
		}
	}
	if !strings.Contains(spec, "appToken: {type: http, scheme: bearer}") {
		t.Error("OpenAPI does not define HTTP bearer application-token authentication")
	}
	if !strings.Contains(spec, "enum: [available, no_data]") {
		t.Error("OpenAPI observation status does not distinguish available from no-data")
	}
}
