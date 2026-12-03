package check

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// ParseHTTPHeaders validates a JSON object whose keys and values are HTTP header names and strings.
func ParseHTTPHeaders(value string) (http.Header, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	if len(value) > 8192 {
		return nil, errors.New("keep the request headers to 8 kiB")
	}
	var fields map[string]*string
	if err := json.Unmarshal([]byte(value), &fields); err != nil || fields == nil {
		return nil, errors.New("enter an object with header names and string values")
	}
	headers := make(http.Header, len(fields))
	for name, value := range fields {
		if !httpguts.ValidHeaderFieldName(name) {
			return nil, errors.New("enter valid HTTP header names")
		}
		name = http.CanonicalHeaderKey(name)
		switch name {
		case "Host", "Content-Length", "Transfer-Encoding", "Connection", "Trailer",
			"Upgrade", "Te", "Keep-Alive", "Proxy-Connection", "Proxy-Authorization":
			return nil, errors.New("the HTTP client manages routing, connection and framing headers")
		}
		if value == nil || !httpguts.ValidHeaderFieldValue(*value) {
			return nil, errors.New("enter string values without line breaks or other invalid header characters")
		}
		if _, exists := headers[name]; exists {
			return nil, errors.New("enter each header name once")
		}
		headers.Set(name, *value)
	}
	return headers, nil
}

func sameHTTPOrigin(a, b *url.URL) bool {
	if a.Scheme != b.Scheme || !strings.EqualFold(a.Hostname(), b.Hostname()) {
		return false
	}
	port := "80"
	if a.Scheme == "https" {
		port = "443"
	}
	return cmp.Or(a.Port(), port) == cmp.Or(b.Port(), port)
}
