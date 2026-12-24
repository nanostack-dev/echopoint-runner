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
		log.Error().
			Str("nodeID", n.GetID()).
			Err(err).
			Msg("URL template resolution failed")
		return requestExchange{}, err
	}

	// Resolve headers
	headers := make(map[string]string)
	for k, v := range n.Data.Headers {
		resolved := n.resolveTemplates(v, inputs)
		if s, ok := resolved.(string); ok {
			headers[k] = s
		} else {
			headers[k] = FormatTemplateValue(resolved)
		}
	}

	body := n.resolveTemplates(n.Data.Body, inputs)

	// Resolve query parameters and append them to the URL. Names and values are
	// percent-encoded so that a resolved "+", "&", "#", "=" or space reaches the
	// server as data. A query string already written in the URL is kept as is.
	if len(n.Data.QueryParams) > 0 {
		query := neturl.Values{}
		for k, v := range n.Data.QueryParams {
			resolvedK := n.resolveTemplates(k, inputs)
			resolvedV := n.resolveTemplates(v, inputs)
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

	if isJSONContentType(contentType) {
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

// isJSONContentType reports whether a response declares a JSON body: JSON itself,
// or a type built on it such as application/problem+json (RFC 6839).
func isJSONContentType(contentType string) bool {
	lowered := strings.ToLower(contentType)
	mediaType, _, _ := strings.Cut(lowered, ";")
	return strings.Contains(lowered, "application/json") ||
		strings.HasSuffix(strings.TrimSpace(mediaType), "+json")
}

const utf8BOM = "\xEF\xBB\xBF"

// trimUTF8BOM drops a leading byte order mark, which RFC 8259 lets a JSON parser
// ignore but encoding/json rejects.
func trimUTF8BOM(body []byte) []byte {
	return bytes.TrimPrefix(body, []byte(utf8BOM))
}
