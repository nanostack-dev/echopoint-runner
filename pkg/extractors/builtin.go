package extractors

import (
	"encoding/json"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Built-in extractors register themselves here so UnmarshalExtractor is a pure
// registry lookup — adding a new extractor is one RegisterExtractor call (see the
// http package for statusCode/header), no edits to the dispatch core.
//
//nolint:gochecknoinits // register built-in extractors at package load
func init() {
	registerBuiltin[JSONPathExtractor](spi.ExtractorTypeJSONPath)
	registerBuiltin[XMLPathExtractor](spi.ExtractorTypeXMLPath)
	registerBuiltin[HTMLExtractor](spi.ExtractorTypeHTML)
	registerBuiltin[RegexExtractor](spi.ExtractorTypeRegex)
	registerBuiltin[BodyExtractor](spi.ExtractorTypeBody)
}

func registerBuiltin[T AnyExtractor](extractorType spi.ExtractorType) {
	RegisterExtractor(extractorType, func(data []byte) (AnyExtractor, error) {
		var extractor T
		if err := json.Unmarshal(data, &extractor); err != nil {
			return nil, err
		}
		return extractor, nil
	})
}
