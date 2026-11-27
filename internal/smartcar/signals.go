package smartcar

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"smartcar-broker/internal/broker"
)

type signalsPage struct {
	Data []struct {
		ID         string `json:"id"`
		Type       string `json:"type"`
		Attributes *struct {
			Code   string `json:"code"`
			Name   string `json:"name"`
			Group  string `json:"group"`
			Status *struct {
				Value string `json:"value"`
			} `json:"status"`
			Body json.RawMessage `json:"body"`
		} `json:"attributes"`
		Meta *struct {
			RetrievedAt *string `json:"retrievedAt"`
		} `json:"meta"`
		Links *struct {
			Self string `json:"self"`
		} `json:"links"`
	} `json:"data"`
	Meta *struct {
		PageNumber *int `json:"pageNumber"`
		PageSize   *int `json:"pageSize"`
		TotalCount *int `json:"totalCount"`
	} `json:"meta"`
	Links *struct {
		Self string `json:"self"`
	} `json:"links"`
	Included *struct {
		Vehicle *struct {
			ID         string          `json:"id"`
			Type       string          `json:"type"`
			Attributes json.RawMessage `json:"attributes"`
			Links      *struct {
				Self string `json:"self"`
			} `json:"links"`
		} `json:"vehicle"`
	} `json:"included"`
}

// FetchSignals retrieves supported vehicle signals for startup initialization.
// It generates page URLs locally and never follows provider-supplied links.
func (c *Client) FetchSignals(ctx context.Context, rawUserID, rawVehicleID string) ([]broker.SignalProjection, error) {
	if c == nil || ctx == nil {
		return nil, errors.New("Smartcar signal retrieval requires a client and context")
	}
	userID, err := broker.ParseProviderUserID(rawUserID)
	if err != nil {
		return nil, errors.New("Smartcar user ID is invalid")
	}
	vehicleID, err := broker.ParseVehicleID(rawVehicleID)
	if err != nil || rawVehicleID == "." || rawVehicleID == ".." || strings.ContainsAny(rawVehicleID, `/\`) {
		return nil, errors.New("Smartcar vehicle ID is invalid")
	}
	token, err := c.applicationToken(ctx)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.Parse(c.vehicleEndpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" {
		return nil, errors.New("Smartcar API endpoint is invalid")
	}
	basePath := strings.TrimRight(endpoint.Path, "/")
	baseEscaped := strings.TrimRight(endpoint.EscapedPath(), "/")
	var projections []broker.SignalProjection
	seenIDs, seenCodes := make(map[string]bool), make(map[string]bool)
	count, total, pageSize := 0, -1, 0
	for page := 1; page <= maxConnectionPages; page++ {
		pageURL := *endpoint
		pageURL.Path = basePath + "/vehicles/" + vehicleID.String() + "/signals"
		pageURL.RawPath = baseEscaped + "/vehicles/" + url.PathEscape(vehicleID.String()) + "/signals"
		query := url.Values{}
		query.Set("page[number]", strconv.Itoa(page))
		query.Set("page[size]", strconv.Itoa(providerPageSize))
		pageURL.RawQuery = query.Encode()
		var response signalsPage
		if err := c.getScopedJSON(ctx, pageURL.String(), token, userID.String(), &response); err != nil {
			return nil, err
		}
		if err := validateSignalsPage(response, page, vehicleID.String()); err != nil {
			return nil, err
		}
		currentTotal, currentSize := *response.Meta.TotalCount, *response.Meta.PageSize
		if total == -1 {
			total, pageSize = currentTotal, currentSize
		} else if total != currentTotal || pageSize != currentSize {
			return nil, errors.New("Smartcar signal pagination changed between pages")
		}
		count += len(response.Data)
		if count > total || (count < total && len(response.Data) == 0) {
			return nil, errors.New("Smartcar signal pagination is incomplete")
		}
		observedAt := c.now().UTC()
		if observedAt.IsZero() || observedAt.Before(time.Unix(0, 0)) {
			return nil, errors.New("Smartcar signal observation time is invalid")
		}
		for _, signal := range response.Data {
			if signal.ID == "" || signal.Type != "signal" || signal.Attributes == nil ||
				signal.Attributes.Code == "" || signal.Attributes.Name == "" || signal.Attributes.Group == "" ||
				signal.Attributes.Status == nil || signal.Meta == nil || signal.Links == nil || !validProviderLink(signal.Links.Self) {
				return nil, errors.New("Smartcar returned an invalid signal resource")
			}
			if seenIDs[signal.ID] || seenCodes[signal.Attributes.Code] {
				return nil, errors.New("Smartcar returned duplicate signal resources")
			}
			seenIDs[signal.ID], seenCodes[signal.Attributes.Code] = true, true
			var retrievedAt *time.Time
			if signal.Meta.RetrievedAt != nil {
				parsed, err := time.Parse(time.RFC3339Nano, *signal.Meta.RetrievedAt)
				if err != nil || parsed.Before(time.Unix(0, 0)) {
					return nil, errors.New("Smartcar returned an invalid signal retrieval time")
				}
				value := parsed.UTC()
				retrievedAt = &value
			}
			status := signal.Attributes.Status.Value
			if status != "SUCCESS" && status != "ERROR" && status != "UNAVAILABLE" {
				return nil, errors.New("Smartcar returned an invalid signal status")
			}
			projection, recognized := broker.ProjectStartupSignal(
				vehicleID, signal.Attributes.Code, status, signal.Attributes.Body, retrievedAt, observedAt,
			)
			if recognized {
				projections = append(projections, projection)
			}
		}
		if count == total {
			return projections, nil
		}
	}
	return nil, errors.New("Smartcar returned too many signal pages")
}

func validateSignalsPage(page signalsPage, expectedPage int, vehicleID string) error {
	if page.Data == nil || page.Meta == nil || page.Meta.PageNumber == nil || page.Meta.PageSize == nil ||
		page.Meta.TotalCount == nil || *page.Meta.PageNumber != expectedPage ||
		*page.Meta.PageSize < 1 || *page.Meta.PageSize > providerPageSize ||
		*page.Meta.TotalCount < 0 || *page.Meta.TotalCount > maxConnectionPages*providerPageSize ||
		len(page.Data) > *page.Meta.PageSize || len(page.Data) > *page.Meta.TotalCount ||
		page.Links == nil || !validProviderLink(page.Links.Self) ||
		page.Included == nil || page.Included.Vehicle == nil ||
		page.Included.Vehicle.ID != vehicleID || page.Included.Vehicle.Type != "vehicle" ||
		len(bytes.TrimSpace(page.Included.Vehicle.Attributes)) == 0 ||
		bytes.TrimSpace(page.Included.Vehicle.Attributes)[0] != '{' ||
		page.Included.Vehicle.Links == nil || !validProviderLink(page.Included.Vehicle.Links.Self) {
		return errors.New("Smartcar returned an invalid signal page")
	}
	return nil
}

func validProviderLink(raw string) bool {
	link, err := url.Parse(raw)
	return err == nil && link.Scheme == "https" && link.Host != "" && link.User == nil
}
