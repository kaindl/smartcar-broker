package config

import "testing"

func TestNormalizeListenersCopiesAddressesAndAppliesDefaults(t *testing.T) {
	api := Listener{Addresses: []string{"127.0.0.1"}, Port: 9443, TrustedTerminator: true}
	result, err := NormalizeListeners(Listener{Port: 8443, TrustedTerminator: true}, api)
	if err != nil {
		t.Fatal(err)
	}
	api.Addresses[0] = "192.0.2.1"
	if !result.DefaultWebhookAllInterfaces || len(result.Webhook.Addresses) != 2 || result.API.Addresses[0] != "127.0.0.1" {
		t.Fatalf("unexpected normalized configuration: %#v", result)
	}
}

func TestNormalizeListenersRejectsAmbiguousTLSAndDuplicateAddresses(t *testing.T) {
	valid := Listener{Addresses: []string{"127.0.0.1"}, Port: 9443, TrustedTerminator: true}
	for _, invalid := range []Listener{
		{Port: 8443, TLSCertFile: "cert", TLSKeyFile: "key", TrustedTerminator: true},
		{Port: 8443, Addresses: []string{"127.0.0.1", "127.0.0.1"}, TrustedTerminator: true},
		{Port: 8443, Addresses: []string{"224.0.0.1"}, TrustedTerminator: true},
	} {
		if _, err := NormalizeListeners(invalid, valid); err == nil {
			t.Fatalf("accepted invalid listener: %#v", invalid)
		}
	}
}

func TestLoadListenersParsesIndependentEnvironment(t *testing.T) {
	env := map[string]string{
		"SMARTCAR_BROKER_WEBHOOK_PORT":               "8443",
		"SMARTCAR_BROKER_WEBHOOK_TRUSTED_TERMINATOR": "true",
		"SMARTCAR_BROKER_API_ADDRESSES":              "127.0.0.1, ::1",
		"SMARTCAR_BROKER_API_PORT":                   "9443",
		"SMARTCAR_BROKER_API_TLS_CERT":               "api.crt",
		"SMARTCAR_BROKER_API_TLS_KEY":                "api.key",
	}
	read := func(key string) string { return env[key] }
	result, err := LoadListeners(read)
	if err != nil {
		t.Fatal(err)
	}
	if result.Webhook.Port != 8443 || result.API.Port != 9443 || len(result.API.Addresses) != 2 || result.API.Addresses[1] != "::1" {
		t.Fatalf("unexpected environment configuration: %#v", result)
	}
	env["SMARTCAR_BROKER_WEBHOOK_TRUSTED_TERMINATOR"] = "perhaps"
	if _, err := LoadListeners(read); err == nil {
		t.Fatal("accepted invalid trusted terminator setting")
	}
}
