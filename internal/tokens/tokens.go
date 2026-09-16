package tokens

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalidRequest  = errors.New("invalid request")
	ErrCourseNotFound  = errors.New("course not found")
	ErrBindingConflict = errors.New("Student and Telegram IDs conflict with an existing enrollment")
)

type Request struct {
	CourseID   int64  `json:"course_id"`
	StudentID  string `json:"student_id"`
	TelegramID int64  `json:"telegram_id"`
}

type Result struct {
	CourseID  int64  `json:"course_id"`
	StudentID string `json:"student_id"`
	Token     string `json:"token"`
	Created   bool   `json:"created"`
}

func (r Request) validate() error {
	if r.CourseID <= 0 || r.TelegramID <= 0 || r.StudentID == "" ||
		!utf8.ValidString(r.StudentID) || utf8.RuneCountInString(r.StudentID) > 128 ||
		strings.TrimSpace(r.StudentID) != r.StudentID || strings.ContainsRune(r.StudentID, '\x00') {
		return ErrInvalidRequest
	}
	return nil
}

func Issue(ctx context.Context, db *sql.DB, req Request) (Result, error) {
	if err := req.validate(); err != nil {
		return Result{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()
	var courseID int64
	// Serialize issuance per course without blocking foreign-key checks.
	err = tx.QueryRowContext(ctx, `SELECT id FROM courses WHERE id=$1 FOR NO KEY UPDATE`, req.CourseID).Scan(&courseID)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, ErrCourseNotFound
	}
	if err != nil {
		return Result{}, err
	}

	result := Result{CourseID: courseID, StudentID: req.StudentID}
	var enrollmentID int64
	err = tx.QueryRowContext(ctx, `INSERT INTO enrollments(course_id,student_id,telegram_id)
  VALUES ($1,$2,$3) ON CONFLICT DO NOTHING RETURNING id`, courseID, req.StudentID, req.TelegramID).Scan(&enrollmentID)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `SELECT id FROM enrollments
   WHERE course_id=$1 AND student_id=$2 AND telegram_id=$3 FOR UPDATE`, courseID, req.StudentID, req.TelegramID).Scan(&enrollmentID)
		if errors.Is(err, sql.ErrNoRows) {
			return Result{}, ErrBindingConflict
		}
	}
	if err != nil {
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
