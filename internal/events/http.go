package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const Path = "/api/v2/courses/{course_code}/labs/{lab_code}/events"

var codePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func NewHandler(db *sql.DB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeError(w, 405, "method_not_allowed", "Use POST")
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			unauthorized(w)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		var enrollmentID, tokenCourseID int64
		var tokenCourseCode string
		err := db.QueryRowContext(ctx, `SELECT e.id,e.course_id,c.code FROM student_tokens t
   JOIN enrollments e ON e.id=t.enrollment_id JOIN courses c ON c.id=e.course_id WHERE t.token=$1`, token).Scan(&enrollmentID, &tokenCourseID, &tokenCourseCode)
		if errors.Is(err, sql.ErrNoRows) {
			unauthorized(w)
			return
		}
		if err != nil {
			writeError(w, 500, "internal_error", "Cannot authenticate event")
			return
		}
		courseCode := r.PathValue("course_code")
		labCode := r.PathValue("lab_code")
		if !codePattern.MatchString(courseCode) || !codePattern.MatchString(labCode) {
			writeError(w, 400, "invalid_request", "Invalid course code or lab code")
			return
		}
		if courseCode != tokenCourseCode {
			writeError(w, 403, "course_mismatch", "Token belongs to another course")
			return
		}
		var labID int64
		err = db.QueryRowContext(ctx, `SELECT id FROM labs WHERE course_id=$1 AND code=$2`, tokenCourseID, labCode).Scan(&labID)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "lab_not_found", "Lab not found")
			return
		}
		if err != nil {
			writeError(w, 500, "internal_error", "Cannot resolve lab")
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeError(w, 415, "unsupported_media_type", "Expected application/json")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeError(w, 413, "request_too_large", "Request exceeds 64 KiB")
			} else {
				writeError(w, 400, "invalid_request", "Cannot read request")
			}
			return
		}
		event, err := parse(body)
		if err != nil {
			writeError(w, 400, "invalid_request", ErrInvalidEvent.Error())
			return
		}
		receipt, err := appendEvent(ctx, db, tokenCourseID, enrollmentID, labID, event)
		if err != nil {
			// Do not expose database errors containing event payloads.
			writeError(w, 500, "internal_error", "Cannot save event")
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(receipt)
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, 401, "unauthorized", "Invalid student token")
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}
