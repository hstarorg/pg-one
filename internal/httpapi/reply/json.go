package reply

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/labstack/echo/v5"
)

const (
	DefaultMaxJSONBytes     int64 = 16 * 1024
	MaxSQLJSONBytes         int64 = 512 * 1024
	MaxAgentHeartbeatBytes  int64 = 64 * 1024
	MaxAgentReportJSONBytes int64 = 2 * 1024 * 1024
)

func DecodeJSON(c *echo.Context, target any) error {
	return DecodeJSONWithLimit(c, target, DefaultMaxJSONBytes)
}

func DecodeJSONWithLimit(c *echo.Context, target any, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxJSONBytes
	}
	req := c.Request()
	contentType, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" || req.Body == nil {
		return echo.ErrUnsupportedMediaType
	}
	req.Body = http.MaxBytesReader(c.Response(), req.Body, maxBytes)
	decoder := json.NewDecoder(req.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return invalidJSON(err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return invalidJSON(err)
	}
	return nil
}

func invalidJSON(err error) error {
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		return echo.ErrStatusRequestEntityTooLarge
	}
	return NewError(http.StatusBadRequest, "invalid_json", "Send one valid JSON object.")
}
