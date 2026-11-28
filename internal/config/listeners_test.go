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
