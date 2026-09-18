package tokens

import (
	"context"
	"database/sql"
	"errors"
)

type RotationResult struct {
	CourseCode string `json:"course_code"`
	StudentID  string `json:"student_id"`
	Token      string `json:"token"`
}

func Rotate(ctx context.Context, db *sql.DB, req Request) (RotationResult, error) {
	if err := req.validate(); err != nil {
		return RotationResult{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return RotationResult{}, err
	}
	defer tx.Rollback()
	var courseID int64
	var prefix string
	err = tx.QueryRowContext(ctx, `SELECT id,token_prefix FROM courses WHERE code=$1 FOR NO KEY UPDATE`, req.CourseCode).Scan(&courseID, &prefix)
	if errors.Is(err, sql.ErrNoRows) {
		return RotationResult{}, ErrCourseNotFound
	}
	if err != nil {
		return RotationResult{}, err
	}
	var enrollmentID int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM enrollments
  WHERE course_id=$1 AND student_id=$2 AND telegram_id=$3 FOR UPDATE`, courseID, req.StudentID, req.TelegramID).Scan(&enrollmentID)
	if errors.Is(err, sql.ErrNoRows) {
		var conflict bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM enrollments
   WHERE course_id=$1 AND (student_id=$2 OR telegram_id=$3))`, courseID, req.StudentID, req.TelegramID).Scan(&conflict); err != nil {
			return RotationResult{}, err
		}
		if conflict {
			return RotationResult{}, ErrBindingConflict
		}
		return RotationResult{}, ErrTokenNotFound
	}
	if err != nil {
		return RotationResult{}, err
	}
	var lockedID int64
	err = tx.QueryRowContext(ctx, `SELECT enrollment_id FROM student_tokens WHERE enrollment_id=$1 FOR UPDATE`, enrollmentID).Scan(&lockedID)
	if errors.Is(err, sql.ErrNoRows) {
		return RotationResult{}, ErrTokenNotFound
	}
	if err != nil {
		return RotationResult{}, err
	}
	token, err := generateToken(prefix)
	if err != nil {
		return RotationResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE student_tokens SET token=$1 WHERE enrollment_id=$2`, token, enrollmentID); err != nil {
		return RotationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RotationResult{}, err
	}
	return RotationResult{CourseCode: req.CourseCode, StudentID: req.StudentID, Token: token}, nil
}
