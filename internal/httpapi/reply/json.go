package reply

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/labstack/echo/v5"
)

const maxJSONBytes = 16 * 1024

func DecodeJSON(c *echo.Context, target any) error {
	req := c.Request()
	contentType, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" || req.Body == nil {
		return echo.ErrUnsupportedMediaType
	}
	req.Body = http.MaxBytesReader(c.Response(), req.Body, maxJSONBytes)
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
