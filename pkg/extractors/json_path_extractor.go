package extractors

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/rs/zerolog/log"
	"github.com/theory/jsonpath"
)

// JSONPathExtractor extracts values from JSON using JSONPath expressions (RFC 9535).
type JSONPathExtractor struct {
	Path string `json:"path"`
}

// declaredJSONReader gives the JSON of a body that stayed text although its
// content type, such as application/problem+json, declares JSON.
type declaredJSONReader interface {
	declaredJSON() any
}

func (e JSONPathExtractor) Extract(ctx ResponseContext) (any, error) {
	log.Debug().
		Str("extractorType", string(spi.ExtractorTypeJSONPath)).
		Str("path", e.Path).
		Msg("Starting JSONPath extraction")

	// Parse the JSONPath expression
	path, err := jsonpath.Parse(e.Path)
	if err != nil {
		err = fmt.Errorf("invalid JSONPath expression '%s': %w", e.Path, err)
		return nil, err
	}

	// Get parsed body from context using ParsedBodyReader interface
	var jsonData any

	// Try to get parsed body from context
	pbr, ok := ctx.(ParsedBodyReader)
	if !ok {
		errParsedBody := errors.New("context does not support ParsedBodyReader interface")
		return nil, errParsedBody
	}

	jsonData = pbr.GetParsedBody()
	if jsonData == nil {
		log.Debug().
			Msg("Parsed body is nil, attempting manual JSON parse")
		// Fallback: try to parse raw body manually
		rawBody := pbr.GetRawBody()
		if unmarshalErr := json.Unmarshal(rawBody, &jsonData); unmarshalErr != nil {
			err = fmt.Errorf("failed to parse JSON from body: %w", unmarshalErr)
			return nil, err
		}
	}

	// Execute the JSONPath query
	nodes := path.Select(jsonData)
	if _, isText := jsonData.(string); isText && len(nodes) == 0 {
		if declared, declares := ctx.(declaredJSONReader); declares {
			nodes = path.Select(declared.declaredJSON())
		}
	}

	log.Debug().
		Str("path", e.Path).
		Int("matchCount", len(nodes)).
		Msg("JSONPath query executed")

	// Handle results
	if len(nodes) == 0 {
		jsonPathError := fmt.Errorf("JSONPath '%s' did not match any nodes", e.Path)
		return nil, jsonPathError
	}

	// If single result, return the value directly
	if len(nodes) == 1 {
		log.Debug().
			Str("path", e.Path).
			Msg("JSONPath extraction succeeded with single result")
		return nodes[0], nil
	}

	// If multiple results, return as slice
	results := make([]any, len(nodes))
	copy(results, nodes)
	log.Debug().
		Str("path", e.Path).
		Int("resultCount", len(results)).
		Msg("JSONPath extraction succeeded with multiple results")
	return results, nil
}

func (e JSONPathExtractor) GetType() spi.ExtractorType {
	return spi.ExtractorTypeJSONPath
}

// Target names the JSON path the extractor reads.
func (e JSONPathExtractor) Target() string {
	return e.Path
}
