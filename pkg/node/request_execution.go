package node

import (
	"bytes"
	"encoding/json"
	"fmt"
	neturl "net/url"
	"strings"

	"github.com/rs/zerolog/log"
)

func (n *RequestNode) validateInputsPresent(inputs map[string]any) error {
	for _, dep := range n.InputSchema() {
		if _, exists := inputs[dep]; !exists {
			err := fmt.Errorf("missing required input: %s", dep)
			log.Error().
				Str("nodeID", n.GetID()).
				Str("missingInput", dep).
				Err(err).
				Msg("Input validation failed")
			return err
		}
	}
	return nil
}

func (n *RequestNode) prepareRequest(inputs map[string]any) (requestExchange, error) {
	log.Debug().
		Str("nodeID", n.GetID()).
		Str("rawURL", n.Data.URL).
		Msg("Resolving URL templates")

	url, err := n.resolveTemplatesWithError(n.Data.URL, inputs)
	if err != nil {
		err = fmt.Errorf("failed to resolve URL templates: %w", err)
		log.Debug().
			Str("nodeID", n.GetID()).
			Err(err).
			Msg("URL template resolution failed")
		return requestExchange{}, err
	}

	// Resolve headers
	headers := make(map[string]string)
	for k, v := range n.Data.Headers {
		resolved, resolveErr := n.resolveTemplates(v, inputs)
		if resolveErr != nil {
			return requestExchange{}, fmt.Errorf("failed to resolve header %q: %w", k, resolveErr)
		}
		headers[k] = FormatTemplateValue(resolved)
	}

	body, err := n.resolveTemplates(n.Data.Body, inputs)
	if err != nil {
		return requestExchange{}, fmt.Errorf("failed to resolve body templates: %w", err)
	}

	// Resolve query parameters and append them to the URL. Names and values are
	// percent-encoded so that a resolved "+", "&", "#", "=" or space reaches the
	// server as data. A query string already written in the URL is kept as is.
	if len(n.Data.QueryParams) > 0 {
		query := neturl.Values{}
		for k, v := range n.Data.QueryParams {
			resolvedK, keyErr := n.resolveTemplates(k, inputs)
			if keyErr != nil {
				return requestExchange{}, fmt.Errorf("failed to resolve query parameter name: %w", keyErr)
			}
			resolvedV, valueErr := n.resolveTemplates(v, inputs)
			if valueErr != nil {
				return requestExchange{}, fmt.Errorf("failed to resolve query parameter %q: %w", k, valueErr)
			}
			query.Add(FormatTemplateValue(resolvedK), FormatTemplateValue(resolvedV))
		}
		if strings.Contains(url, "?") {
			url += "&" + query.Encode()
		} else {
			url += "?" + query.Encode()
		}
	}

	log.Debug().
		Str("nodeID", n.GetID()).
		Str("method", n.Data.Method).
		Int("timeout", n.Data.Timeout).
		Msg("Making HTTP request")

	return requestExchange{URL: url, Headers: headers, Body: body}, nil
}

func (n *RequestNode) parseResponseBody(contentType string, respBody []byte) any {
	log.Debug().
		Str("nodeID", n.GetID()).
		Str("contentType", contentType).
		Msg("Parsing response body")

	if strings.Contains(contentType, "application/json") {
		var parsedBody any
		if unmarshalErr := json.Unmarshal(trimUTF8BOM(respBody), &parsedBody); unmarshalErr != nil {
			log.Warn().
				Str("nodeID", n.GetID()).
				Err(unmarshalErr).
				Msg("JSON parsing failed, treating body as string")
			return string(respBody)
		}
		return parsedBody
	}
	return string(respBody)
}

const utf8BOM = "\xEF\xBB\xBF"

// trimUTF8BOM drops a leading byte order mark, which RFC 8259 lets a JSON parser
// ignore but encoding/json rejects.
func trimUTF8BOM(body []byte) []byte {
	return bytes.TrimPrefix(body, []byte(utf8BOM))
}
