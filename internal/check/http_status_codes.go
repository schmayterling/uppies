package check

import (
	"errors"
	"strconv"
	"strings"
)

type statusCodeRange struct {
	first, last int
}

type httpStatusCodes []statusCodeRange

// ValidateHTTPStatusCodes checks the list of codes and ranges an HTTP monitor accepts.
func ValidateHTTPStatusCodes(value string) error {
	_, err := parseHTTPStatusCodes(value)
	return err
}

func parseHTTPStatusCodes(value string) (httpStatusCodes, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	if len(value) > 1000 {
		return nil, errors.New("keep the status codes to 1000 characters")
	}
	var codes httpStatusCodes
	for part := range strings.SplitSeq(value, ",") {
		start, end, isRange := strings.Cut(part, "-")
		start = strings.TrimSpace(start)
		first, err := strconv.Atoi(start)
		if err != nil || len(start) != 3 || first < 100 || first > 599 {
			return nil, errors.New("use status codes from 100 to 599, for example 200-299, 401")
		}
		last := first
		if isRange {
			end = strings.TrimSpace(end)
			last, err = strconv.Atoi(end)
			if err != nil || len(end) != 3 || last < first || last > 599 {
				return nil, errors.New("use ascending status code ranges from 100 to 599, for example 200-299")
			}
		}
		codes = append(codes, statusCodeRange{first, last})
	}
	return codes, nil
}

func (codes httpStatusCodes) accepts(code int) bool {
	if len(codes) == 0 {
		return code >= 200 && code <= 299
	}
	for _, interval := range codes {
		if code >= interval.first && code <= interval.last {
			return true
		}
	}
	return false
}
