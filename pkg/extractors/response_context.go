package extractors

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
)

const capabilityParsedBody = "parsed_body"

// concreteResponseContext implements all ResponseContext interfaces.
type concreteResponseContext struct {
	resp        *http.Response
	rawBody     []byte
	parsedBody  any
	bodyReader  io.Reader
	contentType string
}

// NewResponseContext creates a new ResponseContext from an HTTP response.
func NewResponseContext(
	resp *http.Response, rawBody []byte, parsedBody any,
) ResponseContext {
	return &concreteResponseContext{
		resp:        resp,
		rawBody:     rawBody,
		parsedBody:  parsedBody,
		bodyReader:  io.NopCloser(io.Reader(nil)),
		contentType: resp.Header.Get("Content-Type"),
	}
}

// ============================================================================
// ResponseContext Interface Implementation
// ============================================================================

func (rc *concreteResponseContext) HasCapability(capability string) bool {
	switch capability {
	case "status":
		return rc.resp != nil
	case "headers":
		return rc.resp != nil
	case "body":
		return rc.rawBody != nil
	case capabilityParsedBody:
		return rc.parsedBody != nil
	case "timing":
		return false // Not implemented yet
	default:
		return false
	}
}
func (rc *concreteResponseContext) GetStatus() int {
	if rc.resp == nil {
		return 0
	}
	return rc.resp.StatusCode
}

func (rc *concreteResponseContext) GetHeader(key string) string {
	if rc.resp == nil {
		return ""
	}
	return rc.resp.Header.Get(key)
}

func (rc *concreteResponseContext) Headers() http.Header {
	if rc.resp == nil {
		return http.Header{}
	}
	return rc.resp.Header
}

func (rc *concreteResponseContext) GetParsedBody() any {
	return rc.parsedBody
}

func (rc *concreteResponseContext) GetRawBody() []byte {
	return rc.rawBody
}

// declaredJSON parses a body whose content type is JSON or built on it (RFC
// 6839), in any letter case. It is nil for another type or a body that is not
// JSON. Only json_path reads it, for a path the text cannot answer: the reported
// body, body outputs and checks of the whole body keep the text the target sent.
func (rc *concreteResponseContext) declaredJSON() any {
	mediaType, _, _ := strings.Cut(strings.ToLower(rc.contentType), ";")
	mediaType = strings.TrimSpace(mediaType)
	if mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json") {
		return nil
	}
	var body any
	if err := json.Unmarshal(bytes.TrimPrefix(rc.rawBody, []byte("\xEF\xBB\xBF")), &body); err != nil {
		return nil
	}
	return body
}

// lazyResponseContext is a concreteResponseContext whose parsed body is built
// on first use, so a large body nothing extracts from is never parsed.
type lazyResponseContext struct {
	concreteResponseContext

	parseOnce sync.Once
	parse     func() any
}

// NewLazyResponseContext is NewResponseContext with the parsed body computed by
// parse when an extractor first asks for it.
func NewLazyResponseContext(resp *http.Response, rawBody []byte, parse func() any) ResponseContext {
	return &lazyResponseContext{
		resp:        resp,
		rawBody:     rawBody,
		bodyReader:  io.NopCloser(io.Reader(nil)),
		contentType: resp.Header.Get("Content-Type"),
		parse:       parse,
	}
}

func (rc *lazyResponseContext) GetParsedBody() any {
	rc.parseOnce.Do(func() {
		rc.parsedBody = rc.parse()
		rc.parse = nil
	})
	return rc.parsedBody
}

func (rc *lazyResponseContext) HasCapability(capability string) bool {
	if capability == capabilityParsedBody {
		return rc.GetParsedBody() != nil
	}
	return rc.concreteResponseContext.HasCapability(capability)
}
