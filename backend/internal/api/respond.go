package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"sentinel/internal/platform/logx"
	"sentinel/internal/service"
	"sentinel/internal/store"
)

const maxBody = 64 << 10

type apiError struct {
	Code      string            `json:"code"`
	Message   string            `json:"message"`
	Fields    map[string]string `json:"fields,omitempty"`
	RequestID string            `json:"request_id"`
}

func errorBody(code, msg, reqID string, fields map[string]string) map[string]apiError {
	return map[string]apiError{"error": {Code: code, Message: msg, Fields: fields, RequestID: reqID}}
}

type badRequest struct{ msg string }

func (e *badRequest) Error() string { return e.msg }

func bad(format string, a ...any) error { return &badRequest{msg: fmt.Sprintf(format, a...)} }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
}

// writeError maps domain/service errors to consistent JSON responses.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	reqID := requestID(r)
	var ve *service.ValidationError
	var ce *service.ConflictError
	var br *badRequest
	var fe *forbiddenError
	var rl *rateLimited
	var mbe *http.MaxBytesError
	switch {
	case errors.Is(err, errUnauthenticated):
		writeJSON(w, http.StatusUnauthorized, errorBody("unauthenticated", "Sign in to continue.", reqID, nil))
	case errors.Is(err, errCSRF):
		writeJSON(w, http.StatusForbidden, errorBody("csrf_failed", "Request rejected by CSRF protection. Reload the page and try again.", reqID, nil))
	case errors.As(err, &fe):
		writeJSON(w, http.StatusForbidden, errorBody("forbidden", fe.Error(), reqID, nil))
	case errors.Is(err, service.ErrForbidden):
		writeJSON(w, http.StatusForbidden, errorBody("forbidden", "Your role does not allow this action.", reqID, nil))
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody("not_found", "Not found.", reqID, nil))
	case errors.As(err, &ve):
		writeJSON(w, http.StatusUnprocessableEntity, errorBody("validation_failed", "Some fields need attention.", reqID, ve.Fields))
	case errors.As(err, &ce):
		writeJSON(w, http.StatusConflict, errorBody("conflict", ce.Msg, reqID, nil))
	case errors.As(err, &mbe):
		writeJSON(w, http.StatusRequestEntityTooLarge, errorBody("payload_too_large", "Request body is too large.", reqID, nil))
	case errors.As(err, &br):
		writeJSON(w, http.StatusBadRequest, errorBody("bad_request", br.msg, reqID, nil))
	case errors.As(err, &rl):
		w.Header().Set("Retry-After", strconv.Itoa(int(rl.retryAfter.Seconds())+1))
		writeJSON(w, http.StatusTooManyRequests, errorBody("rate_limited", "Too many requests. Try again shortly.", reqID, nil))
	case errors.Is(err, errServiceUnavailable):
		writeJSON(w, http.StatusServiceUnavailable, errorBody("unavailable", err.Error(), reqID, nil))
	default:
		logx.FromContext(r.Context(), s.Log).Error("request failed", "err", err, "path", r.URL.Path)
		writeJSON(w, http.StatusInternalServerError, errorBody("internal", "Internal error. Reference: "+reqID, reqID, nil))
	}
}

var errServiceUnavailable = errors.New("dependency unavailable")

// decode reads a bounded JSON body into v, rejecting unknown fields and
// non-JSON content types (which also forces a CORS preflight for cross-site callers).
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct != "application/json" {
		return bad("Content-Type must be application/json.")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return mbe
		}
		var se *json.SyntaxError
		var te *json.UnmarshalTypeError
		switch {
		case errors.As(err, &se):
			return bad("Malformed JSON at position %d.", se.Offset)
		case errors.As(err, &te):
			return bad("Field %q has the wrong type.", te.Field)
		case errors.Is(err, io.EOF):
			return bad("Request body is empty.")
		}
		return bad("Invalid request body: %s", err.Error())
	}
	if dec.More() {
		return bad("Request body must contain a single JSON object.")
	}
	return nil
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// pathID validates a UUID path segment; malformed IDs are a 404, not a 500.
func pathID(r *http.Request, name string) (string, error) {
	v := r.PathValue(name)
	if !uuidRe.MatchString(v) {
		return "", store.ErrNotFound
	}
	return v, nil
}

func optionalUUID(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	if !uuidRe.MatchString(v) {
		return "", bad("Invalid id %q.", v)
	}
	return v, nil
}

func intParam(r *http.Request, name string, def, min, max int) (int, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < min || n > max {
		return 0, bad("%s must be an integer between %d and %d.", name, min, max)
	}
	return n, nil
}

func timeParam(r *http.Request, name string) (*time.Time, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return nil, bad("%s must be an RFC 3339 timestamp.", name)
	}
	t = t.UTC()
	return &t, nil
}

func oneOf(r *http.Request, name string, allowed ...string) (string, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return "", nil
	}
	for _, a := range allowed {
		if v == a {
			return v, nil
		}
	}
	return "", bad("%s must be one of %v.", name, allowed)
}

func hashToken(raw string) []byte {
	h := sha256.Sum256([]byte(raw))
	return h[:]
}

func constantEq(a, b string) bool {
	return len(a) > 0 && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
