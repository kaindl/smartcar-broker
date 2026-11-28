package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	"go.yaml.in/yaml/v3"
)

const DefaultConfigPath = "/etc/smartcar-broker/config.yaml"
const maxConfigSize = 1 << 20

type Deployment struct {
	Webhook  DeploymentListener `yaml:"webhook"`
	API      DeploymentListener `yaml:"api"`
	Database struct {
		Path string `yaml:"path"`
	} `yaml:"database"`
	Operator struct {
		SocketPath *string `yaml:"socket_path"`
		GroupID    *int    `yaml:"group_id"`
	} `yaml:"operator"`
	Provider struct {
		ApplicationIDFile   string `yaml:"application_id_file"`
		ClientSecretFile    string `yaml:"client_secret_file"`
		ManagementTokenFile string `yaml:"management_token_file"`
		RedirectURI         string `yaml:"redirect_uri"`
	} `yaml:"provider"`
}

type DeploymentListener struct {
	Addresses         []string `yaml:"addresses"`
	Port              int      `yaml:"port"`
	TLSCertFile       *string  `yaml:"tls_cert_file"`
	TLSKeyFile        *string  `yaml:"tls_key_file"`
	TrustedTerminator bool     `yaml:"trusted_terminator"`
}

var deploymentFields = map[string]map[string]string{
	"webhook":  {"addresses": "strings", "port": "int", "tls_cert_file": "string", "tls_key_file": "string", "trusted_terminator": "bool"},
	"api":      {"addresses": "strings", "port": "int", "tls_cert_file": "string", "tls_key_file": "string", "trusted_terminator": "bool"},
	"database": {"path": "string"},
	"operator": {"socket_path": "string", "group_id": "int"},
	"provider": {"application_id_file": "string", "client_secret_file": "string", "management_token_file": "string", "redirect_uri": "string"},
}

// LoadDeployment reads one strictly typed configuration without validating
// invocation-specific requirements or inspecting referenced files.
func LoadDeployment(path string) (Deployment, error) {
	fail := func(category string) (Deployment, error) {
		return Deployment{}, fmt.Errorf("configuration %s: %s", strconv.QuoteToASCII(path), category)
	}
	file, err := os.Open(path)
	if err != nil {
		return fail("cannot open file")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxConfigSize+1))
	if err != nil {
		return fail("cannot read file")
	}
	if len(data) > maxConfigSize {
		return fail("file exceeds size limit")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return fail("invalid or empty YAML")
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return fail("invalid or multiple YAML documents")
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return fail("root must be a mapping")
	}
	if err := validateDeploymentNode(document.Content[0]); err != nil {
		return fail(err.Error())
	}
	var result Deployment
	if err := document.Content[0].Decode(&result); err != nil {
		return fail("invalid field type or integer range")
	}
	return result, nil
}

func validateDeploymentNode(root *yaml.Node) error {
	if !plainNode(root) {
		return errors.New("anchors, aliases and explicit tags are not allowed")
	}
	sections := make(map[string]bool)
	for i := 0; i < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]
		if !plainNode(key) || key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			return errors.New("invalid section key")
		}
		fields, known := deploymentFields[key.Value]
		if !known {
			return errors.New("unknown section")
		}
		if sections[key.Value] {
			return errors.New("duplicate section")
		}
		sections[key.Value] = true
		if !plainNode(value) || value.Kind != yaml.MappingNode {
			return fmt.Errorf("%s must be a mapping without anchors or tags", key.Value)
		}
		seen := make(map[string]bool)
		for j := 0; j < len(value.Content); j += 2 {
			field, item := value.Content[j], value.Content[j+1]
			if !plainNode(field) || field.Kind != yaml.ScalarNode || field.Tag != "!!str" {
				return fmt.Errorf("%s contains an invalid key", key.Value)
			}
			kind, known := fields[field.Value]
			if !known {
				return fmt.Errorf("%s contains an unknown field", key.Value)
			}
			name := key.Value + "." + field.Value
			if seen[field.Value] {
				return fmt.Errorf("%s is duplicated", name)
			}
			seen[field.Value] = true
			if !validDeploymentValue(item, kind) {
				return fmt.Errorf("%s has an invalid type or value", name)
			}
		}
	}
	return nil
}

func plainNode(node *yaml.Node) bool {
	return node.Anchor == "" && node.Kind != yaml.AliasNode && node.Style&yaml.TaggedStyle == 0
}

func validDeploymentValue(node *yaml.Node, kind string) bool {
	if !plainNode(node) {
		return false
	}
	if kind == "strings" {
		if node.Kind != yaml.SequenceNode {
			return false
		}
		for _, item := range node.Content {
			if !validDeploymentValue(item, "string") {
				return false
			}
		}
		return true
	}
	if node.Kind != yaml.ScalarNode {
		return false
	}
	switch kind {
	case "string":
		return node.Tag == "!!str"
	case "bool":
		return node.Tag == "!!bool" && (node.Value == "true" || node.Value == "false")
	case "int":
		if node.Style != 0 || node.Value == "" {
			return false
		}
		for _, c := range node.Value {
			if c < '0' || c > '9' {
				return false
			}
		}
		value, err := strconv.ParseUint(node.Value, 10, strconv.IntSize-1)
		if err != nil {
			return false
		}
		node.Tag = "!!int"
		node.Value = strconv.FormatUint(value, 10)
		return true
	}
	return false
}
