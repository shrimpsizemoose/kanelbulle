// Package tokens implements PostgreSQL-backed enrollment token issuance.
package tokens

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"github.com/lib/pq"
)

var (
	ErrInvalidRequest  = errors.New("invalid request")
	ErrCourseNotFound  = errors.New("course not found")
	ErrNotEnrolled     = errors.New("not enrolled")
	ErrBindingConflict = errors.New("Telegram binding conflicts with an existing enrollment")
	usernamePattern    = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
)

type Request struct {
	CourseID         int64  `json:"course_id"`
	TelegramID       int64  `json:"telegram_id"`
	TelegramUsername string `json:"telegram_username,omitempty"`
}

type Result struct {
	CourseID  int64  `json:"course_id"`
	StudentID string `json:"student_id"`
	Token     string `json:"token"`
	Created   bool   `json:"created"`
}

func (r *Request) normalize() error {
	usernameProvided := strings.TrimSpace(r.TelegramUsername) != ""
	r.TelegramUsername = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(r.TelegramUsername), "@"))
	if r.CourseID <= 0 || r.TelegramID <= 0 {
		return ErrInvalidRequest
	}
	if usernameProvided && !usernamePattern.MatchString(r.TelegramUsername) {
		return ErrInvalidRequest
	}
	return nil
}

// Issue binds and retrieves/creates a token in one transaction. The short course
// lock serializes token requests within a course; unrelated courses remain independent.
// NO KEY UPDATE allows concurrent foreign-key checks for analytics inserts.
func Issue(ctx context.Context, db *sql.DB, req Request) (Result, error) {
	if err := req.normalize(); err != nil {
		return Result{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()
	var courseID int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM courses WHERE id=$1 FOR NO KEY UPDATE`, req.CourseID).Scan(&courseID)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, ErrCourseNotFound
	}
	if err != nil {
		return Result{}, err
	}

	result := Result{CourseID: courseID}
	var enrollmentID int64
	err = tx.QueryRowContext(ctx, `SELECT id, student_id FROM enrollments
  WHERE course_id=$1 AND telegram_id=$2 FOR UPDATE`, courseID, req.TelegramID).Scan(&enrollmentID, &result.StudentID)
	if errors.Is(err, sql.ErrNoRows) {
		if req.TelegramUsername == "" {
			return Result{}, ErrInvalidRequest
		}
		err = tx.QueryRowContext(ctx, `SELECT id, student_id FROM enrollments
   WHERE course_id=$1 AND telegram_username=$2 AND telegram_id IS NULL FOR UPDATE`, courseID, req.TelegramUsername).Scan(&enrollmentID, &result.StudentID)
		if errors.Is(err, sql.ErrNoRows) {
			var claimed bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM enrollments
    WHERE course_id=$1 AND telegram_username=$2 AND telegram_id IS NOT NULL)`, courseID, req.TelegramUsername).Scan(&claimed)
			if err != nil {
				return Result{}, err
			}
			if claimed {
				return Result{}, ErrBindingConflict
			}
			return Result{}, ErrNotEnrolled
		}
		if err != nil {
			return Result{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE enrollments SET telegram_id=$1 WHERE id=$2`, req.TelegramID, enrollmentID)
		if err != nil {
			var pgErr *pq.Error
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return Result{}, ErrBindingConflict
			}
			return Result{}, err
		}
	} else if err != nil {
		return Result{}, err
	}

	err = tx.QueryRowContext(ctx, `UPDATE student_tokens SET
  request_count=request_count+1, last_requested_at=clock_timestamp()
  WHERE enrollment_id=$1 RETURNING token`, enrollmentID).Scan(&result.Token)
	if errors.Is(err, sql.ErrNoRows) {
		var random [32]byte
		if _, err := rand.Read(random[:]); err != nil {
			return Result{}, err
		}
		result.Token = "knb2_" + hex.EncodeToString(random[:])
		_, err = tx.ExecContext(ctx, `INSERT INTO student_tokens(enrollment_id,token) VALUES ($1,$2)`, enrollmentID, result.Token)
		if err != nil {
			return Result{}, err
		}
		result.Created = true
	} else if err != nil {
		return Result{}, err
	}
	if err := tx.Commit(); err != nil {
		return Result{}, err
	}
	return result, nil
}
