package alert

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strconv"
	"strings"
)

const (
	maxWebhookTemplateBytes = 8 << 10
	maxWebhookBodyBytes     = 64 << 10
)

var errWebhookBodyTooLarge = errors.New("the rendered webhook body exceeds 64 KiB")

// ValidateWebhookBody accepts a blank template or one JSON object with supported placeholders.
func ValidateWebhookBody(source string) error {
	if strings.TrimSpace(source) == "" {
		return nil
	}
	_, err := renderWebhookBody(source, webhookPayload{})
	return err
}

func renderWebhookBody(source string, payload webhookPayload) ([]byte, error) {
	if len(source) > maxWebhookTemplateBytes {
		return nil, errors.New("keep the webhook body template to 8 KiB")
	}
	fields := map[string]string{
		"event": payload.Event, "project": payload.Project, "monitor": payload.Monitor,
		"target": payload.Target, "error": payload.Error, "at": payload.At,
		"down_for_seconds": strconv.FormatInt(payload.DownForSeconds, 10), "text": payload.Text,
	}
	invalidObject := errors.New("enter one valid JSON object")
	decoder := jsontext.NewDecoder(strings.NewReader(source))
	if decoder.PeekKind() != jsontext.KindBeginObject {
		return nil, invalidObject
	}
	var rendered bytes.Buffer
	// As with the default payload, replace invalid bytes from upstream event text.
	encoder := jsontext.NewEncoder(&rendered, jsontext.AllowInvalidUTF8(true))
	for {
		depth := decoder.StackDepth()
		container, items := decoder.StackIndex(depth)
		token, err := decoder.ReadToken()
		if errors.Is(err, io.EOF) && depth == 0 && items == 1 {
			return bytes.TrimSpace(rendered.Bytes()), nil
		}
		if err != nil || (depth == 0 && items != 0) {
			return nil, invalidObject
		}
		// Names and values alternate in objects. Substitute only in string values.
		objectName := container == jsontext.KindBeginObject && items%2 == 0
		if token.Kind() == jsontext.KindString && !objectName {
			value, err := expandWebhookPlaceholders(token.String(), fields)
			if err != nil {
				return nil, err
			}
			token = jsontext.String(value)
		}
		if err := encoder.WriteToken(token); err != nil {
			return nil, errors.New("the webhook body could not be encoded as JSON")
		}
		if encoder.OutputOffset() > maxWebhookBodyBytes {
			return nil, errWebhookBodyTooLarge
		}
	}
}

func expandWebhookPlaceholders(value string, fields map[string]string) (string, error) {
	if !strings.Contains(value, "{{") {
		return value, nil
	}
	var expanded strings.Builder
	for {
		before, rest, found := strings.Cut(value, "{{")
		if expanded.Len()+len(before) > maxWebhookBodyBytes {
			return "", errWebhookBodyTooLarge
		}
		expanded.WriteString(before)
		if !found {
			return expanded.String(), nil
		}
		key, after, closed := strings.Cut(rest, "}}")
		replacement, known := fields[strings.TrimSpace(key)]
		if !closed || !known {
			return "", errors.New("use supported webhook placeholders such as {{monitor}} or {{text}}")
		}
		if expanded.Len()+len(replacement) > maxWebhookBodyBytes {
			return "", errWebhookBodyTooLarge
		}
		expanded.WriteString(replacement)
		value = after
	}
}
