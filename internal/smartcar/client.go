// Package smartcar contains the validated Smartcar REST and Connect boundary.
package smartcar

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"smartcar-broker/internal/broker"
)

const (
	defaultIAMEndpoint     = "https://iam.smartcar.com/oauth2/token"
	defaultVehicleEndpoint = "https://vehicle.api.smartcar.com/v3"
	defaultConnectEndpoint = "https://connect.smartcar.com/oauth/authorize"
	maxProviderResponse    = 2 << 20
	providerPageSize       = 50
	maxConnectionPages     = 100
)

// SecretResolver reads a credential from a protected external secret store.
// The returned byte slice is owned by the caller. The Smartcar client retains
// references only, never provider credentials.
type SecretResolver interface {
	ResolveSecret(context.Context, broker.SecretReference) ([]byte, error)
}

// Config contains references to protected provider credentials. It must not
// contain plaintext credential values.
type Config struct {
	HTTPClient             *http.Client
	Secrets                SecretResolver
	ApplicationIDReference broker.SecretReference
	ClientSecretReference  broker.SecretReference
	// DebugLog receives sanitized diagnostics and must be safe for concurrent calls.
	DebugLog func(string)
}

// Vehicle is validated metadata returned by Smartcar's Connections API.
type Vehicle struct {
	ID             broker.VehicleID
	Make           string
	Model          string
	Year           int
	PowertrainType string
	Mode           string
}

// Client calls only Smartcar's application-authenticated REST API and creates
// Connect URLs. Telemetry reads are implemented by the startup workflow.
type Client struct {
	httpClient *http.Client
	secrets    SecretResolver
	appIDRef   broker.SecretReference
	secretRef  broker.SecretReference
	debugLog   func(string)

	iamEndpoint     string
	vehicleEndpoint string
	connectEndpoint string
	now             func() time.Time

	tokenMu     sync.Mutex
	accessToken string
	tokenExpiry time.Time
}

// NewClient creates a Smartcar client using production HTTPS endpoints.
func NewClient(config Config) (*Client, error) {
	if config.Secrets == nil || config.ApplicationIDReference.IsZero() ||
		config.ClientSecretReference.IsZero() {
		return nil, errors.New("Smartcar client requires protected credential references")
	}
	httpClient := config.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{
		httpClient:      httpClient,
		secrets:         config.Secrets,
		appIDRef:        config.ApplicationIDReference,
		secretRef:       config.ClientSecretReference,
		debugLog:        config.DebugLog,
		iamEndpoint:     defaultIAMEndpoint,
		vehicleEndpoint: defaultVehicleEndpoint,
		connectEndpoint: defaultConnectEndpoint,
		now:             time.Now,
	}, nil
}

func (c *Client) debug(message string) {
	if c.debugLog != nil {
		c.debugLog(message)
	}
}

func transportFailure(err error) string {
	var dns *net.DNSError
	var network net.Error
	var unknownAuthority x509.UnknownAuthorityError
	var invalidCertificate x509.CertificateInvalidError
	var hostname x509.HostnameError
	var tlsRecord tls.RecordHeaderError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.As(err, &dns):
		return "DNS failure"
	case errors.As(err, &unknownAuthority), errors.As(err, &invalidCertificate),
		errors.As(err, &hostname), errors.As(err, &tlsRecord):
		return "TLS failure"
	default:
		return "network or TLS failure"
	}
}

// BuildConnectURL constructs the browser authorization URL without starting a
// provider request. Redirect URI and state are validated before inclusion.
func (c *Client) BuildConnectURL(ctx context.Context, redirect broker.RedirectURI, state string) (string, error) {
	if c == nil || ctx == nil || c.secrets == nil || redirect.IsZero() || !validState(state) {
		return "", errors.New("invalid Smartcar Connect configuration")
	}
	applicationID, err := c.secrets.ResolveSecret(ctx, c.appIDRef)
	if err != nil || !validCredential(applicationID) {
		return "", errors.New("Smartcar application credential is unavailable")
	}
	defer clear(applicationID)

	endpoint, err := url.Parse(c.connectEndpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" {
		return "", errors.New("Smartcar Connect endpoint is invalid")
	}
	query := endpoint.Query()
	query.Set("application_id", string(applicationID))
	query.Set("redirect_uri", redirect.String())
	query.Set("response_type", "none")
	query.Set("state", state)
	endpoint.RawQuery = query.Encode()
	return endpoint.String(), nil
}

// VerifyConnection confirms that Smartcar has an active connection for the
// user returned from the browser flow. Redirect parameters alone are not proof.
func (c *Client) VerifyConnection(ctx context.Context, rawUserID string) error {
	vehicles, err := c.ListVehicles(ctx, rawUserID)
	if err != nil {
		if c != nil {
			c.debug("Smartcar Connect verification failed")
		}
		return err
	}
	if len(vehicles) == 0 {
		c.debug("Smartcar Connect verification found no active connections")
		return errors.New("Smartcar did not confirm an active connection")
	}
	return nil
}

// ListVehicles returns active connected vehicles for a validated Smartcar user.
// It follows numbered pages generated locally and never follows provider URLs.
func (c *Client) ListVehicles(ctx context.Context, rawUserID string) ([]Vehicle, error) {
	if c == nil || ctx == nil {
		return nil, errors.New("Smartcar vehicle discovery requires a client and context")
	}
	userID, err := broker.ParseProviderUserID(rawUserID)
	if err != nil {
		c.debug("Smartcar connection verification received an invalid user ID")
		return nil, errors.New("Smartcar user ID is invalid")
	}
	token, err := c.applicationToken(ctx)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.Parse(c.vehicleEndpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" {
		c.debug("Smartcar API endpoint is invalid")
		return nil, errors.New("Smartcar API endpoint is invalid")
	}
	basePath := strings.TrimRight(endpoint.Path, "/")

	vehicles := make([]Vehicle, 0)
	seen := make(map[string]struct{})
	for page := 1; page <= maxConnectionPages; page++ {
		query := url.Values{}
		query.Set("filter[userId]", userID.String())
		query.Set("page[number]", strconv.Itoa(page))
		query.Set("page[size]", strconv.Itoa(providerPageSize))
		pageURL := *endpoint
		pageURL.Path = basePath + "/connections"
		pageURL.RawQuery = query.Encode()

		var response connectionsResponse
		if err := c.getJSON(ctx, pageURL.String(), token, &response); err != nil {
			return nil, err
		}
		if err := validateConnectionsPage(response, page); err != nil {
			c.debug("Smartcar returned invalid connection pagination")
			return nil, err
		}
		for _, record := range response.Data {
			if record.Attributes.User.ID != userID.String() {
				c.debug("Smartcar returned a connection for an unexpected user")
				return nil, errors.New("Smartcar returned a connection for an unexpected user")
			}
			if record.Attributes.Status.Name != "ACTIVE" &&
				record.Attributes.Status.Name != "DEGRADED" &&
				record.Attributes.Status.Name != "DISABLED" {
				c.debug("Smartcar returned an invalid connection status")
				return nil, errors.New("Smartcar returned an invalid connection status")
			}
			vehicleID, err := broker.ParseVehicleID(record.Relationships.Vehicle.Data.ID)
			if err != nil {
				c.debug("Smartcar returned an invalid vehicle identifier")
				return nil, errors.New("Smartcar returned an invalid vehicle identifier")
			}
			summary := record.Attributes.Vehicle
			if err := validateVehicleSummary(summary); err != nil {
				c.debug("Smartcar returned invalid vehicle metadata")
				return nil, err
			}
			if record.Attributes.Status.Name != "ACTIVE" {
				continue
			}
			if _, duplicate := seen[vehicleID.String()]; duplicate {
				continue
			}
			seen[vehicleID.String()] = struct{}{}
			vehicles = append(vehicles, Vehicle{
				ID:             vehicleID,
				Make:           summary.Make,
				Model:          summary.Model,
				Year:           summary.Year,
				PowertrainType: summary.PowertrainType,
				Mode:           summary.Mode,
			})
		}
		if page*providerPageSize >= response.Meta.TotalCount {
			return vehicles, nil
		}
	}
	c.debug("Smartcar returned too many connection pages")
	return nil, errors.New("Smartcar returned too many connection pages")
}

func (c *Client) applicationToken(ctx context.Context) (string, error) {
	now := c.now().UTC()
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.accessToken != "" && now.Add(time.Minute).Before(c.tokenExpiry) {
		return c.accessToken, nil
	}

	clientID, err := c.secrets.ResolveSecret(ctx, c.appIDRef)
	if err != nil || !validCredential(clientID) {
		c.debug("Smartcar application credential is unavailable")
		return "", errors.New("Smartcar application credential is unavailable")
	}
	clientSecret, err := c.secrets.ResolveSecret(ctx, c.secretRef)
	if err != nil || !validCredential(clientSecret) {
		clear(clientID)
		c.debug("Smartcar client credential is unavailable")
		return "", errors.New("Smartcar client credential is unavailable")
	}
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", string(clientID))
	form.Set("client_secret", string(clientSecret))
	clear(clientID)
	clear(clientSecret)
	body := []byte(form.Encode())
	defer clear(body)

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.iamEndpoint, bytes.NewReader(body))
	if err != nil {
		c.debug("could not create Smartcar authentication request")
		return "", errors.New("could not create Smartcar authentication request")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := c.do(request)
	if err != nil {
		c.debug("Smartcar authentication request failed (" + transportFailure(err) + ")")
		return "", errors.New("Smartcar authentication request failed")
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		c.debug(fmt.Sprintf("Smartcar authentication failed with HTTP status %d", response.StatusCode))
		return "", fmt.Errorf("Smartcar authentication failed with HTTP status %d", response.StatusCode)
	}
	var token tokenResponse
	if err := decodeProviderJSON(response.Body, &token); err != nil ||
		!validCredential([]byte(token.AccessToken)) ||
		!strings.EqualFold(token.TokenType, "Bearer") ||
		token.ExpiresIn < 60 || token.ExpiresIn > 24*60*60 {
		c.debug("Smartcar returned an invalid application token response")
		return "", errors.New("Smartcar returned an invalid application token response")
	}
	c.accessToken = token.AccessToken
	c.tokenExpiry = now.Add(time.Duration(token.ExpiresIn) * time.Second)
	return c.accessToken, nil
}

func (c *Client) getJSON(ctx context.Context, endpoint, accessToken string, destination any) error {
	return c.getScopedJSON(ctx, endpoint, accessToken, "", destination)
}

func (c *Client) getScopedJSON(ctx context.Context, endpoint, accessToken, userID string, destination any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		c.debug("could not create Smartcar API request")
		return errors.New("could not create Smartcar API request")
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	if userID != "" {
		request.Header.Set("sc-user-id", userID)
	}
	response, err := c.do(request)
	if err != nil {
		c.debug("Smartcar API request failed (" + transportFailure(err) + ")")
		return errors.New("Smartcar API request failed")
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		c.debug(fmt.Sprintf("Smartcar API returned HTTP status %d", response.StatusCode))
		return fmt.Errorf("Smartcar API returned HTTP status %d", response.StatusCode)
	}
	if err := decodeProviderJSON(response.Body, destination); err != nil {
		c.debug("Smartcar returned an invalid API response")
		return errors.New("Smartcar returned an invalid API response")
	}
	return nil
}

func (c *Client) do(request *http.Request) (*http.Response, error) {
	client := *c.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return client.Do(request)
}

func decodeProviderJSON(reader io.Reader, destination any) error {
	limited := io.LimitReader(reader, maxProviderResponse+1)
	data, err := io.ReadAll(limited)
	if err != nil || len(data) == 0 || len(data) > maxProviderResponse {
		return errors.New("provider response exceeds limits or cannot be read")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("provider response contains trailing JSON")
	}
	return nil
}

func validState(value string) bool {
	if len(value) < 32 || len(value) > 256 {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || character == '-' || character == '_') {
			return false
		}
	}
	return true
}

func validCredential(value []byte) bool {
	return len(value) > 0 && len(value) <= 4096 && !bytes.ContainsAny(value, "\r\n\x00")
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
}

type connectionsResponse struct {
	Data []connectionRecord `json:"data"`
	Meta struct {
		PageNumber int `json:"pageNumber"`
		PageSize   int `json:"pageSize"`
		TotalCount int `json:"totalCount"`
	} `json:"meta"`
}

type connectionRecord struct {
	Attributes struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		Status struct {
			Name string `json:"name"`
		} `json:"status"`
		Vehicle vehicleSummary `json:"vehicle"`
	} `json:"attributes"`
	Relationships struct {
		Vehicle struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		} `json:"vehicle"`
	} `json:"relationships"`
}

type vehicleSummary struct {
	Make           string `json:"make"`
	Model          string `json:"model"`
	Year           int    `json:"year"`
	PowertrainType string `json:"powertrainType"`
	Mode           string `json:"mode"`
}

func validateConnectionsPage(response connectionsResponse, expectedPage int) error {
	if response.Meta.PageNumber != expectedPage || response.Meta.PageSize < 1 ||
		response.Meta.PageSize > providerPageSize || response.Meta.TotalCount < 0 ||
		len(response.Data) > response.Meta.PageSize || response.Meta.TotalCount < len(response.Data) {
		return errors.New("Smartcar returned invalid connection pagination metadata")
	}
	if response.Meta.TotalCount > maxConnectionPages*providerPageSize {
		return errors.New("Smartcar connection list exceeds supported limits")
	}
	return nil
}

func validateVehicleSummary(summary vehicleSummary) error {
	if len(summary.Make) == 0 || len(summary.Make) > 100 ||
		len(summary.Model) == 0 || len(summary.Model) > 100 ||
		summary.Year < 1886 || summary.Year > 2200 ||
		summary.Mode != "live" && summary.Mode != "simulated" ||
		len(summary.PowertrainType) > 40 {
		return errors.New("Smartcar returned invalid vehicle metadata")
	}
	return nil
}
