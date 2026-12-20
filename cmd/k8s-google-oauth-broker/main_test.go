package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfigUsesMountedCredentialsAndListenerDefaults(t *testing.T) {
	setValidEnvironment(t, "https://callback.example.test/oauth/callback")
	config, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if config.namespace != "example" || config.secretName != "state" || config.deploymentName != "broker" || config.clientID != "client-id" || config.clientSecret != "client-secret" {
		t.Fatal("configuration did not read the namespace, Secret name, or mounted client credentials")
	}
	if config.internalAddr != ":8792" || config.callbackAddr != ":8794" {
		t.Fatal("listener defaults did not keep the internal and callback ports separate")
	}
	if len(config.scopes) != 2 || config.scopes[0] != "scope.one" || config.scopes[1] != "scope.two" {
		t.Fatal("configured scopes were not split on whitespace")
	}
}

func TestLoadConfigRejectsNonHTTPSCallbackURI(t *testing.T) {
	setValidEnvironment(t, "http://callback.example.test/oauth/callback")
	if _, err := loadConfig(); err == nil {
		t.Fatal("loadConfig accepted a non-HTTPS callback URI")
	}
}

func setValidEnvironment(t *testing.T, redirectURI string) {
	t.Helper()
	dir := t.TempDir()
	clientIDFile := filepath.Join(dir, "client-id")
	clientSecretFile := filepath.Join(dir, "client-secret")
	if err := os.WriteFile(clientIDFile, []byte("client-id\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(clientSecretFile, []byte("client-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"POD_NAMESPACE": "example", "TOKEN_SECRET_NAME": "state", "BROKER_DEPLOYMENT_NAME": "broker",
		"GOOGLE_OAUTH_CLIENT_ID_FILE": clientIDFile, "GOOGLE_OAUTH_CLIENT_SECRET_FILE": clientSecretFile,
		"GOOGLE_OAUTH_REDIRECT_URI": redirectURI, "GOOGLE_OAUTH_SCOPES": "scope.one scope.two",
		"INTERNAL_ADDR": "", "CALLBACK_ADDR": "",
	} {
		t.Setenv(name, value)
	}
}
