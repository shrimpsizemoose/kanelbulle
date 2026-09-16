package tokens

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

const Path = "/internal/v2/student-tokens"

// NewHandler requires a dedicated service credential; it never falls back to
// student tokens. Register it on Path without a method pattern to keep 405 JSON.
func NewHandler(db *sql.DB, serviceToken string) (http.Handler, error) {
	if strings.TrimSpace(serviceToken) == "" {
		return nil, fmt.Errorf("service token is required")
	}
	expected := sha256.Sum256([]byte("Bearer " + serviceToken))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Use POST")
			return
		}
		supplied := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if subtle.ConstantTimeCompare(expected[:], supplied[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, "unauthorized", "Invalid service credentials")
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Expected application/json")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4*1024))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "Request exceeds 4 KiB")
			} else {
				writeError(w, http.StatusBadRequest, "invalid_request", "Cannot read request")
			}
			return
		}
		var req *Request
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil || req == nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "Expected a token request object")
			return
		}
		if decoder.Decode(new(any)) != io.EOF {
			writeError(w, http.StatusBadRequest, "invalid_request", "Expected a single JSON object")
			return
		}
		if err := req.normalize(); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "Invalid course ID, Telegram ID or username")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		result, err := Issue(ctx, db, *req)
		switch {
		case err == nil:
			_ = json.NewEncoder(w).Encode(result)
		case errors.Is(err, ErrInvalidRequest):
			writeError(w, http.StatusBadRequest, "invalid_request", "Username is required for initial matching")
		case errors.Is(err, ErrCourseNotFound):
			writeError(w, http.StatusNotFound, "course_not_found", "Course not found")
		case errors.Is(err, ErrNotEnrolled):
			writeError(w, http.StatusNotFound, "not_enrolled", "No matching enrollment")
		case errors.Is(err, ErrBindingConflict):
			writeError(w, http.StatusConflict, "binding_conflict", "Enrollment is bound to another Telegram ID")
		default:
			// Database errors can contain row values and credentials. Never return them.
			writeError(w, http.StatusInternalServerError, "internal_error", "Token request failed")
		}
	}), nil
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}
