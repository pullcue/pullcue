package githubapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// Error is an answer from GitHub's API that is not a success. A rate limit
// is one of these too, with GitHub's own status and message.
type Error struct {
	// Method and Path name the call, without its query.
	Method string
	Path   string
	// Status is the HTTP status GitHub answered with.
	Status int
	// Message is GitHub's explanation, when it gave one.
	Message string
}

func (e *Error) Error() string {
	s := fmt.Sprintf("GitHub %s %s: %d %s", e.Method, e.Path, e.Status, http.StatusText(e.Status))
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// IsNotFound reports whether err is GitHub answering 404.
func IsNotFound(err error) bool { return hasStatus(err, http.StatusNotFound) }

// IsUnauthorized reports whether err is GitHub answering 401, which it does
// when it refuses the credentials a call was made with.
func IsUnauthorized(err error) bool { return hasStatus(err, http.StatusUnauthorized) }

func hasStatus(err error, status int) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.Status == status
}

// maxErrorBody is as much of an error's body as is read for its message.
const maxErrorBody = 64 << 10

// newError builds the error for a response that is not a success.
func newError(method, path string, resp *http.Response) *Error {
	e := &Error{Method: method, Path: path, Status: resp.StatusCode}
	var body struct {
		Message string `json:"message"`
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if json.Unmarshal(data, &body) == nil {
		e.Message = body.Message
	}
	return e
}
