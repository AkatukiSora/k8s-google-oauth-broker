package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/akatukisora/k8s-google-oauth-broker/internal/broker"
)

type runtimeConfig struct {
	namespace      string
	secretName     string
	deploymentName string
	clientID       string
	clientSecret   string
	redirectURI    string
	scopes         []string
	internalAddr   string
	callbackAddr   string
}

func main() {
	if err := serve(); err != nil {
		slog.Error("broker stopped", "code", "startup_failed")
		os.Exit(1)
	}
}

func serve() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	clusterConfig, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	client, err := kubernetes.NewForConfig(clusterConfig)
	if err != nil {
		return err
	}
	if err := initializeStateSecret(context.Background(), client.AppsV1().Deployments(cfg.namespace), client.CoreV1().Secrets(cfg.namespace), cfg.namespace, cfg.deploymentName, cfg.secretName); err != nil {
		return err
	}
	service, err := broker.New(broker.Config{
		Namespace:  cfg.namespace,
		SecretName: cfg.secretName,
		OAuthConfig: &oauth2.Config{
			ClientID: cfg.clientID, ClientSecret: cfg.clientSecret,
			RedirectURL: cfg.redirectURI, Scopes: cfg.scopes, Endpoint: google.Endpoint,
		},
		Scopes: cfg.scopes, SecretClient: client.CoreV1().Secrets(cfg.namespace), Logger: slog.Default(),
	})
	if err != nil {
		return err
	}
	servers := []*http.Server{
		{Addr: cfg.internalAddr, Handler: service.InternalHandler(), ReadHeaderTimeout: 5 * time.Second},
		{Addr: cfg.callbackAddr, Handler: service.PublicHandler(), ReadHeaderTimeout: 5 * time.Second},
	}
	serverErrors := make(chan error, len(servers))
	for _, server := range servers {
		go func(server *http.Server) {
			serverErrors <- server.ListenAndServe()
		}(server)
	}
	return <-serverErrors
}

func loadConfig() (runtimeConfig, error) {
	var cfg runtimeConfig
	var err error
	if cfg.namespace, err = requiredEnv("POD_NAMESPACE"); err != nil || len(validation.IsDNS1123Label(cfg.namespace)) != 0 {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	if cfg.secretName, err = requiredEnv("TOKEN_SECRET_NAME"); err != nil || len(validation.IsDNS1123Subdomain(cfg.secretName)) != 0 {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	if cfg.deploymentName, err = requiredEnv("BROKER_DEPLOYMENT_NAME"); err != nil || len(validation.IsDNS1123Subdomain(cfg.deploymentName)) != 0 {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	clientIDPath, err := requiredEnv("GOOGLE_OAUTH_CLIENT_ID_FILE")
	if err != nil {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	clientSecretPath, err := requiredEnv("GOOGLE_OAUTH_CLIENT_SECRET_FILE")
	if err != nil {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	clientID, err := os.ReadFile(clientIDPath)
	if err != nil {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	clientSecret, err := os.ReadFile(clientSecretPath)
	if err != nil {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	cfg.clientID = strings.TrimSpace(string(clientID))
	cfg.clientSecret = strings.TrimSpace(string(clientSecret))
	if cfg.clientID == "" || cfg.clientSecret == "" {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	cfg.redirectURI, err = requiredEnv("GOOGLE_OAUTH_REDIRECT_URI")
	if err != nil {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	redirect, err := url.Parse(cfg.redirectURI)
	if err != nil || redirect.Scheme != "https" || redirect.Host == "" || redirect.Path != "/oauth/callback" || redirect.User != nil || redirect.RawQuery != "" || redirect.Fragment != "" {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	scopeValue, err := requiredEnv("GOOGLE_OAUTH_SCOPES")
	if err != nil {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	cfg.scopes = strings.Fields(scopeValue)
	if len(cfg.scopes) == 0 {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	cfg.internalAddr = optionalEnv("INTERNAL_ADDR", ":8792")
	cfg.callbackAddr = optionalEnv("CALLBACK_ADDR", ":8794")
	if _, _, err := net.SplitHostPort(cfg.internalAddr); err != nil {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	if _, _, err := net.SplitHostPort(cfg.callbackAddr); err != nil {
		return runtimeConfig{}, errors.New("invalid broker configuration")
	}
	return cfg, nil
}

func requiredEnv(name string) (string, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return "", errors.New("required environment variable is missing")
	}
	return value, nil
}

func optionalEnv(name, fallback string) string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	return value
}
