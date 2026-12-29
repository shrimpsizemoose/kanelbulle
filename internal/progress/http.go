package progress

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/shrimpsizemoose/kanelbulle/internal/serviceauth"
)

const Path = "/internal/v2/courses/{course_code}/progress"

var courseCodePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type lab struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type entry struct {
	StudentID     string     `json:"student_id"`
	LabCode       string     `json:"lab_code"`
	EventCount    int64      `json:"event_count"`
	Runs          int64      `json:"runs"`
	FirstFinishAt *time.Time `json:"first_finish_at"`
	LastEventAt   time.Time  `json:"last_event_at"`
}

type report struct {
	CourseCode string  `json:"course_code"`
	Labs       []lab   `json:"labs"`
	Progress   []entry `json:"progress"`
}

func NewHandler(db *sql.DB, serviceToken string) (http.Handler, error) {
	validBearer, err := serviceauth.NewBearer(serviceToken)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeError(w, 405, "method_not_allowed", "Use GET")
			return
		}
		if !validBearer(r.Header.Get("Authorization")) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, 401, "unauthorized", "Invalid service credentials")
			return
		}
		code := r.PathValue("course_code")
		if !courseCodePattern.MatchString(code) {
			writeError(w, 400, "invalid_request", "Invalid course code")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		result, err := read(ctx, db, code)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, 404, "course_not_found", "Course not found")
		case err != nil:
			writeError(w, 500, "internal_error", "Cannot read progress")
		default:
			_ = json.NewEncoder(w).Encode(result)
		}
	}), nil
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func read(ctx context.Context, db *sql.DB, code string) (report, error) {
	// Keep the course and its labs even when no events have arrived.
	rows, err := db.QueryContext(ctx, `
		SELECT l.code, l.display_name, e.student_id, count(a.id), count(DISTINCT a.run_id),
		       min(a.received_at) FILTER (WHERE a.event_type = '100_lab_finish'), max(a.received_at)
		FROM courses c
		LEFT JOIN labs l ON l.course_id = c.id
		LEFT JOIN analytics_events a ON a.course_id = c.id AND a.lab_id = l.id
		LEFT JOIN enrollments e ON e.course_id = c.id AND e.id = a.enrollment_id
		WHERE c.code = $1
		GROUP BY l.code, l.display_name, e.student_id
		ORDER BY l.code, e.student_id`, code)
	if err != nil {
		return report{}, err
	}
	defer rows.Close()
	return scanReport(rows, code)
}

func scanReport(rows *sql.Rows, code string) (report, error) {
	result := report{CourseCode: code, Labs: []lab{}, Progress: []entry{}}
	found := false
	for rows.Next() {
		found = true
		var labCode, name, student sql.NullString
		var finish, last sql.NullTime
		var item entry
		if err := rows.Scan(&labCode, &name, &student, &item.EventCount, &item.Runs, &finish, &last); err != nil {
			return result, err
		}
		if !labCode.Valid {
			continue
		}
		// ORDER BY l.code, e.student_id keeps each lab's rows consecutive.
		if len(result.Labs) == 0 || result.Labs[len(result.Labs)-1].Code != labCode.String {
			result.Labs = append(result.Labs, lab{Code: labCode.String, Name: name.String})
		}
		if item.EventCount == 0 {
			continue
		}
		item.StudentID = student.String
		item.LabCode = labCode.String
		item.LastEventAt = last.Time.UTC()
		if finish.Valid {
			t := finish.Time.UTC()
			item.FirstFinishAt = &t
		}
		result.Progress = append(result.Progress, item)
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	if !found {
		return result, sql.ErrNoRows
	}
	return result, nil
}
