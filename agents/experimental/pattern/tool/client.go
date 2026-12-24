package tool

import (
	"net/http"
	"os"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
)

// ClientOptions is Go only: how the image and file analysis tools reach Mistral. Fields left at their zero value
// take the defaults: the key of MISTRAL_API_KEY or MISTRAL_CLIENT_API_KEY, the server of MISTRAL_API_URL (else
// https://api.mistral.ai), http.DefaultClient and up to 5 attempts per request.
type ClientOptions struct {
	// APIKey is the API key.
	APIKey string
	// ServerURL is the Mistral API root, such as https://api.mistral.ai.
	ServerURL string
	// HTTPClient is the client requests go through; its Transport carries proxies and request hooks.
	HTTPClient *http.Client
	// MaxAttempts is how many times a request is sent at most; 1 disables retries.
	MaxAttempts int
}

// key is the options' API key, else the environment's, else "".
func (o ClientOptions) key() string {
	if key := strings.TrimSpace(o.APIKey); key != "" {
		return key
	}
	if key := strings.TrimSpace(os.Getenv(mistral.EnvAPIKey)); key != "" {
		return key
	}
	return strings.TrimSpace(os.Getenv(ClientAPIKeyEnv))
}

// client builds the Mistral client of the options with key.
func (o ClientOptions) client(key string) (*mistral.Client, error) {
	opts := []mistral.Option{mistral.WithAPIKey(key)}
	if o.ServerURL != "" {
		opts = append(opts, mistral.WithServerURL(o.ServerURL))
	}
	if o.HTTPClient != nil {
		opts = append(opts, mistral.WithHTTPClient(o.HTTPClient))
	}
	if o.MaxAttempts > 0 {
		opts = append(opts, mistral.WithMaxAttempts(o.MaxAttempts))
	}
	return mistral.New(opts...)
}
