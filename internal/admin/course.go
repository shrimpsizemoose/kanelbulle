package admin

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

type lab struct {
	ID   int64  `yaml:"id,omitempty"`
	Code string `yaml:"code"`
	Name string `yaml:"name"`
}

func NewCourseHandler(db *sql.DB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !readRequest(w, r) {
			return
		}
		code := r.PathValue("course_code")
		if !codePattern.MatchString(code) {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		c := course{}
		err := db.QueryRowContext(ctx, `SELECT id, code, display_name, token_prefix FROM courses WHERE code=$1`, code).Scan(&c.ID, &c.Code, &c.Name, &c.TokenPrefix)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			log.Print("admin: cannot load course")
			http.Error(w, "Cannot load course", http.StatusInternalServerError)
			return
		}
		data := pageData{Course: &c}
		status := http.StatusOK
		action := r.PostForm.Get("action")
		if r.Method == http.MethodPost && !strings.HasPrefix(action, "yaml-") {
			data.Code = strings.TrimSpace(r.PostForm.Get("code"))
			data.Name = strings.TrimSpace(r.PostForm.Get("name"))
			if !codePattern.MatchString(data.Code) || !validText(data.Name, 200) {
				data.Error = "Код: от 1 до 64 латинских букв, цифр, дефисов или подчёркиваний. Название: от 1 до 200 символов."
				status = http.StatusBadRequest
			} else {
				_, err := db.ExecContext(ctx, `INSERT INTO labs(course_id, code, display_name) VALUES ($1,$2,$3)`, c.ID, data.Code, data.Name)
				var pgErr *pq.Error
				switch {
				case err == nil:
					http.Redirect(w, r, "/admin/courses/"+c.Code, http.StatusSeeOther)
					return
				case errors.As(err, &pgErr) && pgErr.Code == "23505":
					data.Error = "В этом курсе уже есть лабораторная с таким кодом."
					status = http.StatusConflict
				default:
					log.Print("admin: cannot create lab")
					data.Error = "Не удалось сохранить лабораторную. Попробуйте ещё раз."
					status = http.StatusInternalServerError
				}
			}
		}
		rows, err := db.QueryContext(ctx, `SELECT id, code, display_name FROM labs WHERE course_id=$1 ORDER BY code`, c.ID)
		if err != nil {
			log.Print("admin: cannot load labs")
			http.Error(w, "Cannot load labs", http.StatusInternalServerError)
			return
		}
		data.Labs, err = scanLabs(rows)
		if err != nil {
			http.Error(w, "Cannot load labs", http.StatusInternalServerError)
			return
		}
		data.YAML.Text = encodeCourse(c, data.Labs)
		if r.Method == http.MethodPost && strings.HasPrefix(action, "yaml-") {
			if editYAML(w, r.WithContext(ctx), db, &data) {
				return
			}
			if r.Header.Get("HX-Request") == "true" {
				render(w, "yaml-panel", http.StatusOK, data)
				return
			}
		}
		render(w, "course.html", status, data)
	})
}

func scanLabs(rows *sql.Rows) ([]lab, error) {
	defer rows.Close()
	var labs []lab
	for rows.Next() {
		var l lab
		if err := rows.Scan(&l.ID, &l.Code, &l.Name); err != nil {
			return nil, err
		}
		labs = append(labs, l)
	}
	return labs, rows.Err()
}

func NewLabHandler(db *sql.DB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !readRequest(w, r) {
			return
		}
		code, labCode := r.PathValue("course_code"), r.PathValue("lab_code")
		if !codePattern.MatchString(code) || !codePattern.MatchString(labCode) {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		c := course{}
		l := lab{}
		err := db.QueryRowContext(ctx, `SELECT c.id,c.code,c.display_name,l.id,l.code,l.display_name FROM courses c
   JOIN labs l ON l.course_id=c.id WHERE c.code=$1 AND l.code=$2`, code, labCode).Scan(&c.ID, &c.Code, &c.Name, &l.ID, &l.Code, &l.Name)
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Cannot load lab", http.StatusInternalServerError)
			return
		}
		data := pageData{Course: &c, Lab: &l}
		status := http.StatusOK
		if r.Method == http.MethodPost {
			if r.PostForm.Get("confirm") != "delete" || r.PostForm.Get("lab_id") != strconv.FormatInt(l.ID, 10) {
				data.Error = "Подтвердите удаление этой лабораторной."
				status = http.StatusBadRequest
			} else {
				deleted, err := deleteLab(ctx, db, c.ID, l.ID)
				if err != nil {
					data.Error = "Не удалось удалить лабораторную."
					status = http.StatusInternalServerError
				} else if !deleted {
					data.Error = "Лабораторную с событиями удалить нельзя."
					status = http.StatusConflict
				} else {
					http.Redirect(w, r, "/admin/courses/"+c.Code, http.StatusSeeOther)
					return
				}
			}
		}
		err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM analytics_events WHERE lab_id=$1)`, l.ID).Scan(&data.HasEvents)
		if err != nil {
			http.Error(w, "Cannot load lab events", http.StatusInternalServerError)
			return
		}
		render(w, "lab.html", status, data)
	})
}

func deleteLab(ctx context.Context, db *sql.DB, courseID, labID int64) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var locked int64
	if err = tx.QueryRowContext(ctx, `SELECT id FROM courses WHERE id=$1 FOR UPDATE`, courseID).Scan(&locked); err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM labs WHERE id=$1 AND course_id=$2
  AND NOT EXISTS(SELECT 1 FROM analytics_events WHERE lab_id=$1)`, labID, courseID)
	if err != nil {
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return false, nil
		}
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return n == 1, nil
}
